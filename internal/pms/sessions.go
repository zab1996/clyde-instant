package pms

import (
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/stream"
)

// Playback modes, as the Status page names them.
const (
	ModeDirectPlay = "Direct play"
	ModeDASH       = "Direct stream (DASH)"
	ModeHLS        = "Direct stream (HLS)"
	ModeHTTP       = "Direct stream (Matroska)"
	ModeConvert    = "Convert"
)

// sessionIdle is how long a session stays listed without any request.
// Playing clients post /:/timeline about every 10 s.
const sessionIdle = 2 * time.Minute

// Session is one client playing one title, built from the requests it
// makes: decision, part range reads, segment fetches and timeline posts.
type Session struct {
	Client, Device, Platform, Product, Address string

	MovieID           int
	item              *catalog.Movie // the view being played
	Title             string
	Year              int
	Release, Provider string // empty for local files and before resolving
	Remote            bool
	Video, Audio      string
	AudioOut          string // what the sound is converted to, "" when it is not
	VideoOut          string // what the picture is converted to, "" when it is not

	Mode       string
	State      string // playing, paused, buffering
	PositionMs int64
	DurationMs int64
	Bytes      int64 // sent to the client
	Started    time.Time
	LastSeen   time.Time
}

func audioOut(a stream.Audio) string {
	if a.Convert {
		return "AAC"
	}
	return ""
}

// Rate is the average bytes per second sent since the session started.
func (s Session) Rate() float64 {
	d := s.LastSeen.Sub(s.Started).Seconds()
	if d < 1 {
		return 0
	}
	return float64(s.Bytes) / d
}

type sessions struct {
	mu        sync.Mutex
	byClient  map[string]*Session
	transcode map[string]string // transcode session id -> client key
}

// plexParam reads an X-Plex-* value from the headers or, as Plex Web sends
// it, the query string.
func plexParam(r *http.Request, name string) string {
	if v := r.Header.Get(name); v != "" {
		return v
	}
	return r.URL.Query().Get(name)
}

// clientKey identifies the playing client. Every Plex app sends its client
// identifier; the address is a fallback for odd requests without one.
func clientKey(r *http.Request) string {
	if id := plexParam(r, "X-Plex-Client-Identifier"); id != "" {
		return id
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return "addr:" + host
}

// touch finds or starts the client's session for movie m and applies fn.
func (ss *sessions) touch(r *http.Request, m *catalog.Movie, fn func(*Session)) {
	key := clientKey(r)
	now := time.Now()
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.byClient == nil {
		ss.byClient = map[string]*Session{}
		ss.transcode = map[string]string{}
	}
	s := ss.byClient[key]
	if s == nil || (m != nil && s.MovieID != m.ID) {
		s = &Session{Started: now, State: "buffering"}
		ss.byClient[key] = s
	}
	if v := plexParam(r, "X-Plex-Product"); v != "" {
		s.Product = v
	}
	if v := plexParam(r, "X-Plex-Device-Name"); v != "" {
		s.Device = v
	}
	if v := plexParam(r, "X-Plex-Platform"); v != "" {
		s.Platform = v
	}
	s.Client = key
	s.Address, _, _ = net.SplitHostPort(r.RemoteAddr)
	if m != nil {
		s.item = m
		s.MovieID, s.Title, s.Year = m.ID, m.DisplayTitle(), m.Year
		s.Release, s.Provider = m.Origin()
		s.Remote = m.Remote()
		if info := m.Info(); info != nil {
			s.DurationMs = info.DurationMs
			if vs := info.Video(); vs != nil {
				s.Video = resolutionName(vs.Width, vs.Height) + " " + strings.ToUpper(codecLabel(vs.Codec))
			}
			if as := info.Audio(); as != nil {
				s.Audio = strings.ToUpper(codecLabel(as.Codec)) + " " + channelLabel(as.Channels)
			}
		}
	}
	s.LastSeen = now
	if fn != nil {
		fn(s)
	}
}

// bindTranscode ties a DASH/HLS session id to the client that opened it, so
// segment fetches (which hls.js sends without client headers) count.
func (ss *sessions) bindTranscode(r *http.Request, id string) {
	if id == "" {
		return
	}
	ss.mu.Lock()
	if ss.transcode != nil {
		ss.transcode[id] = clientKey(r)
	}
	ss.mu.Unlock()
}

// addBytes counts body bytes sent to a client, by client key or, for
// segment fetches, by transcode session id.
func (ss *sessions) addBytes(key, transcodeID string, n int64) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if transcodeID != "" {
		key = ss.transcode[transcodeID]
	}
	if s := ss.byClient[key]; s != nil {
		s.Bytes += n
		s.LastSeen = time.Now()
	}
}

func (ss *sessions) stopTranscode(id string) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if key, ok := ss.transcode[id]; ok {
		delete(ss.byClient, key)
		delete(ss.transcode, id)
	}
}

// timeline applies a client's /:/timeline report.
func (ss *sessions) timeline(r *http.Request, m *catalog.Movie) {
	q := r.URL.Query()
	if q.Get("state") == "stopped" {
		ss.mu.Lock()
		delete(ss.byClient, clientKey(r))
		ss.mu.Unlock()
		return
	}
	ss.touch(r, m, func(s *Session) {
		s.State = q.Get("state")
		if t, err := strconv.ParseInt(q.Get("time"), 10, 64); err == nil {
			s.PositionMs = t
		}
		if d, err := strconv.ParseInt(q.Get("duration"), 10, 64); err == nil && d > 0 {
			s.DurationMs = d
		}
	})
}

// list returns the live sessions, oldest first, dropping idle ones.
func (ss *sessions) list() []Session {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	now := time.Now()
	out := make([]Session, 0, len(ss.byClient))
	for key, s := range ss.byClient {
		if now.Sub(s.LastSeen) > sessionIdle {
			delete(ss.byClient, key)
			continue
		}
		out = append(out, *s)
	}
	for id, key := range ss.transcode {
		if _, ok := ss.byClient[key]; !ok {
			delete(ss.transcode, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out
}

// playing reports whether some client plays m, this very view.
func (ss *sessions) playing(m *catalog.Movie) bool {
	for _, s := range ss.list() {
		if s.item == m {
			return true
		}
	}
	return false
}

// countingWriter reports each body write, so a long range read shows up
// while it runs rather than when it ends.
type countingWriter struct {
	http.ResponseWriter
	add func(n int64)
}

func (c *countingWriter) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.add(int64(n))
	return n, err
}

func (c *countingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }
