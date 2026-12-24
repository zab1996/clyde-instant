package pms

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
	"github.com/zab1996/clyde-instant/internal/stream"
	"github.com/zab1996/clyde-instant/internal/subtitles"
)

// Choosing a subtitle, and giving it to clients that cannot read SRT.

// choiceKey is a viewer and an item. Server.subChoices holds the subtitle
// the viewer picked for it, audChoices the sound track (see picks.go).
type choiceKey struct {
	viewer int64
	item   int
}

// maxChoices bounds what is remembered; choices last until a restart.
const maxChoices = 5000

// selectStreams is PUT /library/parts/{id}?subtitleStreamID=&audioStreamID=:
// the viewer picked a subtitle or a sound track in the player's menu.
func (s *Server) selectStreams(w http.ResponseWriter, r *http.Request) {
	m := s.movieByPath(w, r)
	if m == nil {
		return
	}
	remember := func(param string, choices *map[choiceKey]trackPick, describe func(int) (trackPick, bool)) {
		id, err := strconv.Atoi(r.URL.Query().Get(param))
		if err != nil {
			return
		}
		p, ok := describe(id)
		if !ok {
			slog.Info("picked track not found", "title", m.DisplayTitle(), param, id)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if *choices == nil || len(*choices) >= maxChoices {
			*choices = map[choiceKey]trackPick{}
		}
		(*choices)[choiceKey{viewer(r.Context()), m.ID}] = p
	}
	remember("subtitleStreamID", &s.subChoices, func(id int) (trackPick, bool) { return s.subPick(m, id) })
	remember("audioStreamID", &s.audChoices, func(id int) (trackPick, bool) { return audioPick(m, id) })
	w.WriteHeader(http.StatusOK)
}

// withSubChoice lists only the subtitles the settings want and marks the
// one that plays for the viewer (chosenSub) as selected.
func (s *Server) withSubChoice(ctx context.Context, m *catalog.Movie, media *Node) *Node {
	s.dropUnlistedSubs(media)
	t, on := s.chosenSub(ctx, m)
	for _, part := range media.Children {
		for _, st := range part.Children {
			if attr(st, "streamType") != 3 {
				continue
			}
			st.Unset("selected")
			if on && attr(st, "id") == t.id {
				st.Set("selected", true)
			}
		}
	}
	return media
}

// subtitleScript is /subtitles/:/transcode/universal/start: Plex Web asks for
// the selected subtitle of what it plays as an ASS script, timed from the
// start of the file. The request does not say which one that is.
func (s *Server) subtitleScript(w http.ResponseWriter, r *http.Request) {
	m := s.movieFromRef(r.Context(), r.URL.Query().Get("path"))
	if m == nil {
		http.NotFound(w, r)
		return
	}
	scs := m.Sidecars()
	pick := -1
	if t, on := s.chosenSub(r.Context(), m); on && t.external {
		pick = t.k
	} else if !on && len(scs) > 0 {
		s.mu.Lock()
		_, picked := s.subChoices[choiceKey{viewer(r.Context()), m.ID}]
		s.mu.Unlock()
		if !picked {
			pick = 0 // asked for one: Plex Web turned a subtitle on itself
		}
	}
	if pick < 0 {
		// A subtitle inside the file would need the whole file read first.
		http.NotFound(w, r)
		return
	}
	srt, err := s.sidecarData(r.Context(), m, scs[pick])
	if err != nil {
		slog.Warn("saved subtitle cannot be read", "title", m.DisplayTitle(), "err", err)
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/x-ssa; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write([]byte(subtitles.ToASS(string(srt))))
}

// pendingSubtitleWait bounds how long a request for a pending subtitle's
// file waits for its download.
const pendingSubtitleWait = 15 * time.Second

// sidecarData is a subtitle's file. A pending one (found, not downloaded) is
// downloaded first: a player asking for it means it plays.
func (s *Server) sidecarData(ctx context.Context, m *catalog.Movie, sc catalog.Sidecar) ([]byte, error) {
	if !sc.Pending {
		return os.ReadFile(sc.Path)
	}
	if s.FetchSubtitles == nil {
		return nil, os.ErrNotExist
	}
	ctx, cancel := context.WithTimeout(ctx, pendingSubtitleWait)
	defer cancel()
	start := time.Now()
	s.FetchSubtitles(ctx, m)
	for _, got := range m.Sidecars() {
		if got.Language == sc.Language && !got.Pending {
			slog.Info("pending subtitle downloaded for the player", "title", m.DisplayTitle(), "lang", sc.Language,
				"took", time.Since(start).Round(time.Millisecond))
			return os.ReadFile(got.Path)
		}
	}
	slog.Info("pending subtitle could not be downloaded", "title", m.DisplayTitle(), "lang", sc.Language)
	return nil, os.ErrNotExist
}

// burnFor is the subtitle to draw into a conversion for this request, nil
// for none. Apps ask with subtitles=burn. Plex for Roku, left to decide
// (auto), shows text subtitles itself (as WebVTT, sidecarFile) but not
// picture ones (PGS, VobSub): those are drawn in for it, as PMS does. The
// file's own text tracks are drawn from a downloaded subtitle in their
// language: drawing them from the file would need it all read first.
func (s *Server) burnFor(r *http.Request, m *catalog.Movie) *stream.Burn {
	mode := strings.ToLower(r.URL.Query().Get("subtitles"))
	rokuAuto := isRoku(r) && (mode == "" || mode == "auto")
	if mode != "burn" && !rokuAuto {
		return nil
	}
	ctx := r.Context()
	t, on := s.chosenSub(ctx, m)
	if !on {
		return nil
	}
	if !t.external && compat.ImageSubtitle(t.codec) {
		return &stream.Burn{Stream: t.st.Index}
	}
	if mode != "burn" {
		return nil
	}
	if !t.external {
		found := false
		for _, d := range s.subTracks(m, false) {
			if d.external && sameLanguage(d.lang, t.lang) {
				t, found = d, true
				break
			}
		}
		if !found {
			slog.Info("subtitle not drawn in: the file's own text track, nothing downloaded in its language",
				"title", m.DisplayTitle(), "lang", t.lang)
			return nil
		}
	}
	scs := m.Sidecars()
	if t.k >= len(scs) {
		return nil
	}
	data, err := s.sidecarData(ctx, m, scs[t.k])
	if err != nil {
		slog.Warn("subtitle to draw in cannot be read", "title", m.DisplayTitle(), "err", err)
		return nil
	}
	file, err := stream.SubtitleFile(data)
	if err != nil {
		slog.Warn("subtitle to draw in cannot be saved", "title", m.DisplayTitle(), "err", err)
		return nil
	}
	return &stream.Burn{File: file}
}
