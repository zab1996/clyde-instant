package usenet

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// keepStreams is how many opened releases stay served; older ones are
// dropped (a new play of the same title opens it again).
const keepStreams = 64

// Server serves opened releases over HTTP on a loopback port, each under an
// unguessable path. The rest of Clyde Instant (range proxy, ffprobe, browser
// repackaging) then treats a Usenet release like a debrid link.
type Server struct {
	base string

	mu    sync.Mutex
	media map[string]*Media
	order []string
}

// NewServer listens on 127.0.0.1 on a free port.
func NewServer() (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Server{base: "http://" + ln.Addr().String(), media: map[string]*Media{}}
	go func() {
		if err := http.Serve(ln, s); err != nil {
			slog.Error("usenet stream server stopped", "err", err)
		}
	}()
	return s, nil
}

// Add serves m and returns its URL.
func (s *Server) Add(m *Media) string {
	b := make([]byte, 16)
	rand.Read(b)
	id := hex.EncodeToString(b)
	s.mu.Lock()
	s.media[id] = m
	s.order = append(s.order, id)
	if len(s.order) > keepStreams {
		delete(s.media, s.order[0])
		s.order = s.order[1:]
	}
	s.mu.Unlock()
	return s.base + "/" + id + "/" + safeName(m.Name)
}

func safeName(n string) string {
	return strings.Map(func(r rune) rune {
		if r == '/' || r == '?' || r == '#' || r == '%' || r < 0x20 {
			return '_'
		}
		return r
	}, n)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	s.mu.Lock()
	m := s.media[id]
	s.mu.Unlock()
	if m == nil {
		http.NotFound(w, r)
		return
	}
	// A part that cannot be read fails before any byte is sent: the caller
	// can still move to another copy of the release, which it cannot once
	// the answer has started. A break later ends the connection, and the
	// player's next request for the rest lands here.
	if off := rangeStart(r.Header.Get("Range")); off < m.Size {
		var b [1]byte
		if _, err := m.ReadAt(b[:], off); err != nil && !errors.Is(err, io.EOF) {
			slog.Warn("usenet: cannot read the requested part", "file", m.Name, "offset", off, "err", err)
			http.Error(w, "usenet: "+err.Error(), http.StatusBadGateway)
			return
		}
	}
	rs := io.NewSectionReader(m.ReaderAt, 0, m.Size)
	http.ServeContent(w, r, m.Name, time.Time{}, rs)
}

// rangeStart is where a "bytes=N-..." request starts; 0 otherwise.
func rangeStart(h string) int64 {
	spec, ok := strings.CutPrefix(strings.TrimSpace(h), "bytes=")
	if !ok || strings.Contains(spec, ",") {
		return 0
	}
	from, _, _ := strings.Cut(spec, "-")
	n, err := strconv.ParseInt(strings.TrimSpace(from), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}
