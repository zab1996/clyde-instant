package pms

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/zab1996/clyde-instant/internal/stream"
)

// startMatroska is /video/:/transcode/universal/start (no extension): Plex's
// desktop apps' protocol=http stream, one Matroska body from offset on.
// A seek or quality change is a new request; it replaces the session's
// running one.
func (s *Server) startMatroska(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	logPlaybackParams("start", q)
	m := s.movieFromRef(r.Context(), q.Get("path"))
	if m == nil {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	// An encoder's stream cannot be resumed at a byte: each run writes its
	// own header. A range from 0 is a plain request.
	if rg := r.Header.Get("Range"); rg != "" && !strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(rg, "bytes=")), "0-") {
		http.Error(w, "a converted stream has no byte ranges", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if !s.ensureResolved(w, r, m) {
		return
	}
	if s.conversionRefused(r, m) {
		http.Error(w, "this server is set to direct play only", http.StatusForbidden)
		return
	}
	m, p := s.forClient(r, m)
	if s.planRefused(r, p) {
		http.Error(w, "this server is set to direct play only", http.StatusForbidden)
		return
	}
	if t, ok := s.subInFile(r.Context(), m); ok && p.out.Video.Burn == nil {
		// The app shows it from the stream; Matroska carries picture
		// subtitles (PGS) as well as text, as Ether copies them.
		p.out.CopySub = t.st.Index
		p.out.CopySubToSRT = strings.EqualFold(t.codec, "mov_text")
	}
	if m.Info().Video() == nil {
		http.Error(w, "item has no video", http.StatusUnprocessableEntity)
		return
	}
	session := q.Get("session")
	if session == "" {
		session = q.Get("X-Plex-Session-Identifier")
	}
	if session == "" {
		session = clientKey(r)
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	run := &matroskaRun{cancel: cancel}
	s.mu.Lock()
	if s.matroska == nil {
		s.matroska = map[string]*matroskaRun{}
	}
	if prev := s.matroska[session]; prev != nil {
		prev.cancel() // a seek: the old run's request is still open
	}
	s.matroska[session] = run
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.matroska[session] == run {
			delete(s.matroska, session)
		}
		s.mu.Unlock()
	}()

	offset, _ := strconv.ParseFloat(q.Get("offset"), 64)
	s.sessions.touch(r, m, func(ss *Session) {
		ss.Mode, ss.AudioOut, ss.VideoOut = modeOf(p, ModeHTTP), audioOut(p.out.Audio), videoOut(p)
		ss.Burn = p.out.Video.Burn != nil
	})
	s.sessions.bindTranscode(r, session, m)
	s.logPlay(r, m, modeOf(p, ModeHTTP), &p)
	w.Header().Set("Content-Type", "video/x-matroska")
	w.Header().Set("Accept-Ranges", "none")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		return
	}
	key := clientKey(r)
	out := &countingWriter{ResponseWriter: stallGuard(w, stalledRead), add: func(n int64) { s.sessions.addBytes(key, "", n) }}
	rc := http.NewResponseController(out) // flushes under the stall deadline
	if err := stream.ServeMatroska(ctx, out, func() { _ = rc.Flush() }, m.Source(), p.out, max(offset, 0), q.Get("copyts") == "1"); err != nil {
		slog.Warn("matroska stream failed", "title", m.DisplayTitle(), "err", err)
	}
}

// stopMatroska ends a session's running stream (the app's stop).
func (s *Server) stopMatroska(session string) {
	s.mu.Lock()
	run := s.matroska[session]
	delete(s.matroska, session)
	s.mu.Unlock()
	if run != nil {
		run.cancel()
	}
}

// matroskaRun is one running protocol=http stream.
type matroskaRun struct{ cancel context.CancelFunc }
