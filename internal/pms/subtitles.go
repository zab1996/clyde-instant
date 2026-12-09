package pms

import (
	"context"
	"github.com/zab1996/clyde-instant/internal/lang"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/subtitles"
)

// Choosing a subtitle, and giving it to clients that cannot read SRT.

// choiceKey is a viewer and an item. Server.subChoices holds the subtitle
// stream picked for it (0: none), audChoices the audio stream.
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
	remember := func(param string, choices *map[choiceKey]int) {
		id, err := strconv.Atoi(r.URL.Query().Get(param))
		if err != nil {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if *choices == nil || len(*choices) >= maxChoices {
			*choices = map[choiceKey]int{}
		}
		(*choices)[choiceKey{viewer(r.Context()), m.ID}] = id
	}
	remember("subtitleStreamID", &s.subChoices)
	remember("audioStreamID", &s.audChoices)
	w.WriteHeader(http.StatusOK)
}

func (s *Server) subChoice(ctx context.Context, m *catalog.Movie) (id int, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok = s.subChoices[choiceKey{viewer(ctx), m.ID}]
	return id, ok
}

// withSubChoice marks the subtitle the viewer picked as the selected one;
// without a pick, a downloaded subtitle the settings turned on stays on, else
// the file's own track in the language the settings turn on (see embeddedSub).
func (s *Server) withSubChoice(ctx context.Context, m *catalog.Movie, media *Node) *Node {
	id, ok := s.subChoice(ctx, m)
	if !ok {
		return s.withEmbeddedSub(ctx, m, media)
	}
	for _, part := range media.Children {
		for _, st := range part.Children {
			if attr(st, "streamType") != 3 {
				continue
			}
			st.Unset("selected")
			if attr(st, "id") == id {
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
	if id, ok := s.subChoice(r.Context(), m); ok {
		for k := range scs {
			if childID(m, sidecarBase+k) == id {
				pick = k
			}
		}
	} else {
		for k, sc := range scs {
			if sc.Selected && pick < 0 {
				pick = k
			}
		}
		if pick < 0 && len(scs) > 0 {
			pick = 0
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

// withEmbeddedSub turns on the file's own subtitle track when no downloaded
// one is on and the settings want subtitles for this audio (SubtitleOn): the
// first track in that language that is not just a "forced" one. Before, only
// downloaded subtitles were ever turned on, so a file with English subtitles
// of its own (and nothing downloaded) played without any.
func (s *Server) withEmbeddedSub(ctx context.Context, m *catalog.Movie, media *Node) *Node {
	mi := m.Info()
	if s.SubtitleOn == nil || mi == nil {
		return media
	}
	for _, part := range media.Children {
		for _, st := range part.Children {
			if attr(st, "streamType") == 3 && attr(st, "selected") == true {
				return media // a downloaded subtitle is on already
			}
		}
	}
	audio := ""
	if as := s.audioTrack(ctx, m); as != nil {
		audio = as.Language
	}
	want := s.SubtitleOn(ctx, audio)
	if want == "" {
		return media
	}
	index := -1
	for _, st := range mi.Streams {
		if st.Type == 3 && lang.Same(st.Language, want) && !forcedTrack.MatchString(st.Title) {
			index = st.Index
			break
		}
	}
	if index < 0 {
		return media
	}
	for _, part := range media.Children {
		for _, st := range part.Children {
			if attr(st, "streamType") == 3 && attr(st, "index") == index {
				st.Set("selected", true)
				return media
			}
		}
	}
	return media
}

var forcedTrack = regexp.MustCompile(`(?i)forced`)
