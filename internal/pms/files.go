package pms

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/zab1996/clyde-instant/internal/compat"
	"github.com/zab1996/clyde-instant/internal/subtitles"
)

// The bytes a client plays: the media part and downloaded subtitles.

func (s *Server) partFile(w http.ResponseWriter, r *http.Request) {
	m := s.movieByPath(w, r)
	if m == nil {
		return
	}
	if v := s.tagged(m.ID, r.PathValue("ts")); v != nil {
		m = v // the file this player was given, whatever its viewer has now
	}
	// Clients read the part directly only when they direct play it.
	key := clientKey(r)
	s.sessions.touch(r, m, func(ss *Session) { ss.Mode = ModeDirectPlay })
	w = &countingWriter{ResponseWriter: stallGuard(w, stalledRead), add: func(n int64) { s.sessions.addBytes(key, "", n) }}
	if m.Remote() {
		if !s.ensureResolved(w, r, m) {
			return
		}
		// Apps that read the file straight away (Plezy) make no play queue or
		// decision, where Play otherwise starts (subtitle downloads). Once per
		// play; the stream does not wait for it.
		go s.playStarting(context.WithoutCancel(r.Context()), m, true)
		s.sessions.touch(r, m, nil) // pick up the resolved release
		s.logPlay(r, m, "direct play (the app reads the file)", nil)
		err := proxyRange(w, r, m.StreamURL())
		if err != nil && s.Refresh != nil && r.Context().Err() == nil {
			// Same-release failover: a fresh link for the same file.
			slog.Warn("stream failed; getting a fresh link for the same release", "title", m.DisplayTitle(), "err", err)
			if rerr := s.Refresh(r.Context(), m); rerr == nil {
				s.sessions.touch(r, m, nil)
				err = proxyRange(w, r, m.StreamURL())
			} else {
				slog.Warn("failover failed", "title", m.DisplayTitle(), "err", rerr)
			}
		}
		if err != nil {
			if r.Context().Err() == nil {
				slog.Warn("upstream read failed", "title", m.DisplayTitle(), "err", err)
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
	// Some apps (Plezy) ask with the format as an extension: /library/streams/123.srt
	raw, ext, _ := strings.Cut(r.PathValue("id"), ".")
	id, err := strconv.Atoi(raw)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if id%100 < sidecarBase {
		s.embeddedSubFile(w, r, id, ext)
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
		// The request may not say it comes from a browser, or the reverse.
		for _, class := range []compat.Class{compat.Browser, compat.Native} {
			if v := s.tagged(m.ID, viewKey{m.ID, s.viewerVersion(r.Context()), class, ""}.tag()); v != nil && k < len(v.Sidecars()) {
				m, scs = v, v.Sidecars()
				break
			}
		}
	}
	if k >= len(scs) {
		http.NotFound(w, r)
		return
	}
	if scs[k].Pending && isRoku(r) {
		// Plex for Roku asks for every listed subtitle as playback starts;
		// downloading each one first held the start up. The one that plays
		// is downloaded (it was asked for at Play already).
		if t, on := s.chosenSub(r.Context(), m); !on || !t.external || t.k != k {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	data, err := s.sidecarData(r.Context(), m, scs[k])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	writeSubtitle(w, r, data, ext)
}

// writeSubtitle sends an SRT subtitle in the format the request asks for
// (format=, or the address's extension): SRT, WebVTT or ASS.
func writeSubtitle(w http.ResponseWriter, r *http.Request, data []byte, ext string) {
	format := strings.ToLower(r.URL.Query().Get("format"))
	if format == "" {
		format = strings.ToLower(ext)
	}
	ctype := "text/srt; charset=utf-8"
	switch format {
	case "webvtt", "vtt":
		// Plex for Roku: its player shows nothing when given SRT here.
		data, ctype = []byte(subtitles.ToVTT(string(data))), "text/vtt; charset=utf-8"
	case "ass", "ssa":
		data, ctype = []byte(subtitles.ToASS(string(data))), "text/x-ssa; charset=utf-8"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

// isAndroid reports a request from Plex for Android (phones, Android TV).
func isAndroid(r *http.Request) bool {
	return strings.Contains(strings.ToLower(plexParam(r, "X-Plex-Product")+" "+plexParam(r, "X-Plex-Platform")), "android")
}

// isRoku reports a request from Plex for Roku.
func isRoku(r *http.Request) bool {
	return strings.Contains(strings.ToLower(plexParam(r, "X-Plex-Product")+" "+plexParam(r, "X-Plex-Platform")), "roku")
}
