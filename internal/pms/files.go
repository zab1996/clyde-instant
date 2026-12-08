package pms

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
)

// The bytes a client plays: the media part and downloaded subtitles.

func (s *Server) partFile(w http.ResponseWriter, r *http.Request) {
	m := s.movieByPath(w, r)
	if m == nil {
		return
	}
	// Clients read the part directly only when they direct play it.
	key := clientKey(r)
	s.sessions.touch(r, m, func(ss *Session) { ss.Mode = ModeDirectPlay })
	w = &countingWriter{ResponseWriter: w, add: func(n int64) { s.sessions.addBytes(key, "", n) }}
	if m.Remote() {
		if !s.ensureResolved(w, r, m) {
			return
		}
		s.sessions.touch(r, m, nil) // pick up the resolved release
		err := proxyRange(w, r, m.StreamURL())
		if err != nil && s.Refresh != nil && r.Context().Err() == nil {
			// Same-release failover: a fresh link for the same file.
			slog.Warn("stream failed; getting a fresh link for the same release", "movie", m.Title, "err", err)
			if rerr := s.Refresh(r.Context(), m); rerr == nil {
				s.sessions.touch(r, m, nil)
				err = proxyRange(w, r, m.StreamURL())
			} else {
				slog.Warn("failover failed", "movie", m.Title, "err", rerr)
			}
		}
		if err != nil {
			if r.Context().Err() == nil {
				slog.Warn("upstream read failed", "movie", m.Title, "err", err)
			}
			http.Error(w, err.Error(), http.StatusBadGateway)
		}
		return
	}
	f, err := os.Open(m.File)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.ServeContent(w, r, filepath.Base(m.File), st.ModTime(), f)
}

// sidecarFile serves an external subtitle by its stream id.
func (s *Server) sidecarFile(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id%100 < sidecarBase {
		http.NotFound(w, r)
		return
	}
	m := s.item(r.Context(), id/100)
	if m == nil {
		http.NotFound(w, r)
		return
	}
	scs := m.Sidecars()
	k := id%100 - sidecarBase
	if k >= len(scs) {
		http.NotFound(w, r)
		return
	}
	data, err := os.ReadFile(scs[k].Path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/srt; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}
