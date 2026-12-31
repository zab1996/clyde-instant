package pms

import (
	"context"
	"log/slog"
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
	PlatformVersion, Version                   string // of the client app
	SessionID                                  string // X-Plex-Session-Identifier, when the app sends one

	UserID int64 // plex.tv account playing, 0 when unknown
	Key    int   // PMS sessionKey: numbers sessions in the order they started

	MovieID           int
	item              *catalog.Movie // the view being played
	Title             string
	Year              int
	Release, Provider string // empty for local files and before resolving
	Remote            bool
	Video, Audio      string
	AudioOut          string // what the sound is converted to, "" when it is not
	VideoOut          string // what the picture is converted to, "" when it is not

	StreamStopped bool // ended by its stream being stopped, not by its player

	Burn bool // a subtitle is drawn into the picture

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
	transcode map[string]binding // transcode session id -> its client and title
	nextKey   int

	// changed hears about a session starting, a timeline report and a
	// session ending (State "stopped"), outside the lock.
	changed func(Session)
	// ended hears the transcode sessions of a play that ended (a stopped
	// timeline, or a client gone silent), outside the lock, so their
	// ffmpeg stops now rather than when it idles out.
	ended func(ids []string)
}

// binding is the client and title a transcode session was opened for.
type binding struct {
	key   string
	movie int
}

func (ss *sessions) finish(ids []string) {
	if ss.ended != nil && len(ids) > 0 {
		ss.ended(ids)
	}
}

// dropTranscodes unbinds the transcode sessions of client key (of title
// movie only, when movie is not 0) and returns them. ss.mu is held.
func (ss *sessions) dropTranscodes(key string, movie int) []string {
	var ids []string
	for id, b := range ss.transcode {
		if b.key == key && (movie == 0 || b.movie == movie) {
			ids = append(ids, id)
			delete(ss.transcode, id)
		}
	}
	return ids
}

func (ss *sessions) tell(list ...Session) {
	if ss.changed == nil {
		return
	}
	for _, s := range list {
		ss.changed(s)
	}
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
	if s, events := ss.update(r, m, fn); s != nil {
		ss.tell(events...)
	}
}

// update is touch without the change reports: it returns the session and
// the reports to make (an ended session it replaced, a new one).
func (ss *sessions) update(r *http.Request, m *catalog.Movie, fn func(*Session)) (*Session, []Session) {
	key := clientKey(r)
	now := time.Now()
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.byClient == nil {
		ss.byClient = map[string]*Session{}
		ss.transcode = map[string]binding{}
	}
	var events []Session
	s := ss.byClient[key]
	if s == nil || (m != nil && s.MovieID != m.ID) {
		if s != nil && s.MovieID != 0 {
			ended := *s
			ended.State = "stopped"
			events = append(events, ended)
		}
		ss.nextKey++
		s = &Session{Started: now, State: "buffering", Key: ss.nextKey}
		ss.byClient[key] = s
	}
	fresh := s.MovieID == 0 && m != nil
	if id := viewer(r.Context()); id != 0 {
		s.UserID = id
	}
	if v := plexParam(r, "X-Plex-Platform-Version"); v != "" {
		s.PlatformVersion = v
	}
	if v := plexParam(r, "X-Plex-Version"); v != "" {
		s.Version = v
	}
	if v := plexParam(r, "X-Plex-Session-Identifier"); v != "" {
		s.SessionID = v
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
	if fresh {
		events = append(events, *s)
	}
	return s, events
}

// bindTranscode ties a DASH/HLS session id to the client that opened it, so
// segment fetches (which hls.js sends without client headers) count.
func (ss *sessions) bindTranscode(r *http.Request, id string, m *catalog.Movie) {
	if id == "" {
		return
	}
	b := binding{key: clientKey(r)}
	if m != nil {
		b.movie = m.ID
	}
	ss.mu.Lock()
	if ss.transcode != nil {
		ss.transcode[id] = b
	}
	ss.mu.Unlock()
}

// addBytes counts body bytes sent to a client, by client key or, for
// segment fetches, by transcode session id.
func (ss *sessions) addBytes(key, transcodeID string, n int64) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if transcodeID != "" {
		key = ss.transcode[transcodeID].key
	}
	if s := ss.byClient[key]; s != nil {
		s.Bytes += n
		s.LastSeen = time.Now()
	}
}

func (ss *sessions) stopTranscode(id string) {
	ss.mu.Lock()
	var ended []Session
	if b, ok := ss.transcode[id]; ok {
		ended = ss.end(b.key)
		for i := range ended {
			ended[i].StreamStopped = true
		}
		delete(ss.transcode, id)
	}
	ss.mu.Unlock()
	ss.tell(ended...)
}

// end drops a client's session and returns its stop report. ss.mu is held.
func (ss *sessions) end(key string) []Session {
	s := ss.byClient[key]
	if s == nil {
		return nil
	}
	delete(ss.byClient, key)
	if s.MovieID == 0 {
		return nil
	}
	ended := *s
	ended.State = "stopped"
	return []Session{ended}
}

// timeline applies a client's /:/timeline report.
func (ss *sessions) timeline(r *http.Request, m *catalog.Movie) {
	q := r.URL.Query()
	if q.Get("state") == "stopped" {
		key := clientKey(r)
		ss.mu.Lock()
		if cur := ss.byClient[key]; cur != nil && m != nil && cur.MovieID != 0 && cur.MovieID != m.ID {
			// A late stop for the title before (Up Next, autoplay): the
			// one playing now goes on.
			ss.mu.Unlock()
			return
		}
		ended := ss.end(key)
		var ids []string
		if m != nil {
			ids = ss.dropTranscodes(key, m.ID)
		}
		ss.mu.Unlock()
		ss.finish(ids)
		for i := range ended {
			if t, err := strconv.ParseInt(q.Get("time"), 10, 64); err == nil {
				ended[i].PositionMs = t
			}
		}
		ss.tell(ended...)
		return
	}
	s, events := ss.update(r, m, func(s *Session) {
		s.State = q.Get("state")
		if t, err := strconv.ParseInt(q.Get("time"), 10, 64); err == nil {
			s.PositionMs = t
		}
		if d, err := strconv.ParseInt(q.Get("duration"), 10, 64); err == nil && d > 0 {
			s.DurationMs = d
		}
	})
	// A timeline always reports, as PMS's own "playing" notifications do;
	// a session this report started is reported once.
	ss.mu.Lock()
	now := *s
	ss.mu.Unlock()
	if len(events) == 0 || events[len(events)-1].Key != now.Key {
		events = append(events, now)
	} else {
		events[len(events)-1] = now
	}
	ss.tell(events...)
}

// list returns the live sessions, oldest first, dropping idle ones.
func (ss *sessions) list() []Session {
	ss.mu.Lock()
	now := time.Now()
	out := make([]Session, 0, len(ss.byClient))
	var ended []Session
	var ids []string
	for key, s := range ss.byClient {
		if now.Sub(s.LastSeen) > sessionIdle {
			ended = append(ended, ss.end(key)...)
			ids = append(ids, ss.dropTranscodes(key, 0)...)
			continue
		}
		out = append(out, *s)
	}
	for id, b := range ss.transcode {
		if _, ok := ss.byClient[b.key]; !ok {
			delete(ss.transcode, id)
		}
	}
	ss.mu.Unlock()
	ss.tell(ended...)
	ss.finish(ids)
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

// endTranscodes stops the conversions of a play that has ended: a stopped
// timeline or a client gone silent. Apps do not all ask to stop them
// (Roku and Android often only post the stopped timeline), and a paused
// ffmpeg otherwise holds its source and graphics card session until it
// idles out.
func (s *Server) endTranscodes(ids []string) {
	for _, id := range ids {
		slog.Info("play ended, stopping its conversion", "session", id)
		if s.Streams != nil {
			s.Streams.Stop(id)
		}
		if s.HLS != nil {
			s.HLS.Stop(id)
		}
		s.stopMatroska(id)
	}
}

// Sweep ends sessions of clients gone silent every 30 s until ctx is done,
// so they are reported stopped (Dashboard, Tautulli) and their conversions
// stop, even when nobody lists the sessions.
func (s *Server) Sweep(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sessions.list()
			s.endPlays("", 0, 0)
		}
	}
}
