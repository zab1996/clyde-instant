package pms

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
	"github.com/zab1996/clyde-instant/internal/lang"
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
	remember("subtitleStreamID", &s.subChoices, func(id int) (trackPick, bool) { return s.subPick(r.Context(), m, id) })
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
		for _, d := range s.subTracks(ctx, m, false) {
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

// textSubInFile is the subtitle that plays for the viewer when it is one of
// the file's own text tracks (SRT, ASS...), not a downloaded one or a
// picture one.
func (s *Server) textSubInFile(ctx context.Context, m *catalog.Movie) (subTrack, bool) {
	t, on := s.chosenSub(ctx, m)
	if !on || t.external || t.st == nil || compat.ImageSubtitle(t.codec) {
		return subTrack{}, false
	}
	return t, true
}

// subInFile is the subtitle that plays for the viewer when it is one of the
// file's own tracks, text or picture.
func (s *Server) subInFile(ctx context.Context, m *catalog.Movie) (subTrack, bool) {
	t, on := s.chosenSub(ctx, m)
	if !on || t.external || t.st == nil {
		return subTrack{}, false
	}
	return t, true
}

// embeddedSubKey is the address a player fetches one of the file's own
// subtitles from. Like sidecarKey it keeps the whole item key (childID
// shortens long episode keys).
func embeddedSubKey(m *catalog.Movie, t subTrack) string {
	return "/library/streams/" + strconv.Itoa(m.ID*100+t.id%100)
}

// subFormat is the format Plex names a text subtitle codec by.
func subFormat(codec string) string {
	switch c := strings.ToLower(codec); c {
	case "subrip", "srt", "":
		return "srt"
	default:
		return c
	}
}

// embSubWait bounds how long a request waits for a subtitle being read out
// of the file; the reading goes on, and a later request gets it.
const (
	embSubWait     = 20 * time.Second
	embSubReadTime = 10 * time.Minute
	maxEmbSubs     = 200
)

type embSubKey struct {
	source string
	index  int
}

// embSubJob is one subtitle being read out of a file, or read.
type embSubJob struct {
	done chan struct{}
	data []byte
	err  error
}

// embeddedSubFile serves one of the file's own text subtitles by the key the
// decision gave (embeddedSubKey): a downloaded subtitle in its language when
// there is one (no reading of the file), else the track itself read out of
// the file, which reads all of it, so it is kept for the next requests.
func (s *Server) embeddedSubFile(w http.ResponseWriter, r *http.Request, id int, ext string) {
	m := s.item(r.Context(), id/100)
	if m == nil || m.Info() == nil {
		http.NotFound(w, r)
		return
	}
	var t subTrack
	found := false
	for _, c := range s.subTracks(r.Context(), m, true) {
		if !c.external && c.id%100 == id%100 {
			t, found = c, true
			break
		}
	}
	if !found || t.st == nil || compat.ImageSubtitle(t.codec) {
		http.NotFound(w, r)
		return
	}
	if data, ok := s.downloadedLike(r.Context(), m, t); ok {
		writeSubtitle(w, r, data, ext)
		return
	}
	// Reading the track out of a remote file means reading all of it, far
	// longer than a player waits (Stormy, 0.1.3: the Roku gave up and
	// showed nothing). A downloaded subtitle in its language takes seconds;
	// the decision already started it (startLanguage).
	fctx, cancel := context.WithTimeout(r.Context(), langFetchWait)
	select {
	case <-s.startLanguage(m, t.lang):
	case <-fctx.Done():
	}
	cancel()
	if data, ok := s.downloadedLike(r.Context(), m, t); ok {
		writeSubtitle(w, r, data, ext)
		return
	}
	data, err := s.readEmbeddedSub(r.Context(), m, t)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			slog.Info("subtitle still being read out of the file", "title", m.DisplayTitle(), "lang", t.lang)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		slog.Warn("subtitle could not be read out of the file", "title", m.DisplayTitle(), "lang", t.lang, "err", err)
		http.NotFound(w, r)
		return
	}
	writeSubtitle(w, r, data, ext)
}

// langFetchWait bounds how long a request for one of the file's own tracks
// waits for a subtitle in its language to download.
const langFetchWait = 10 * time.Second

type langFetchKey struct {
	m    *catalog.Movie
	lang string
}

// startLanguage downloads a subtitle in code's language for m (even though
// the file has the language), once at a time; the channel closes when it
// is done. Closed at once when there is nothing to download with.
func (s *Server) startLanguage(m *catalog.Movie, code string) <-chan struct{} {
	l, ok := lang.Find(code)
	if s.FetchSubtitleLanguage == nil || !ok {
		done := make(chan struct{})
		close(done)
		return done
	}
	key := langFetchKey{m, l.Code1}
	s.mu.Lock()
	defer s.mu.Unlock()
	if done, running := s.langFetch[key]; running {
		return done
	}
	if s.langFetch == nil {
		s.langFetch = map[langFetchKey]chan struct{}{}
	}
	done := make(chan struct{})
	s.langFetch[key] = done
	go func() {
		defer func() {
			s.mu.Lock()
			delete(s.langFetch, key)
			s.mu.Unlock()
			close(done)
		}()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		start := time.Now()
		got := s.FetchSubtitleLanguage(ctx, m, l.Code1)
		slog.Info("subtitle for the file's own track", "title", m.DisplayTitle(), "lang", l.Code1, "downloaded", got,
			"took", time.Since(start).Round(time.Millisecond))
	}()
	return done
}

// hasDownloaded reports a downloaded (not pending) subtitle of m in lang.
func hasDownloaded(m *catalog.Movie, code string) bool {
	for _, sc := range m.Sidecars() {
		if !sc.Pending && sameLanguage(sc.Language, code) {
			return true
		}
	}
	return false
}

// downloadedLike is a downloaded subtitle in t's language, SDH as t when
// there is a choice, downloading a pending one.
func (s *Server) downloadedLike(ctx context.Context, m *catalog.Movie, t subTrack) ([]byte, bool) {
	scs := m.Sidecars()
	best := -1
	for k, sc := range scs {
		if k >= maxSidecars || !sameLanguage(sc.Language, t.lang) {
			continue
		}
		if best < 0 || (sc.HI == t.hi && scs[best].HI != t.hi) {
			best = k
		}
	}
	if best < 0 {
		return nil, false
	}
	data, err := s.sidecarData(ctx, m, scs[best])
	if err != nil {
		return nil, false
	}
	return data, true
}

// readEmbeddedSub reads t out of m's file once; requests wait for it up to
// embSubWait.
func (s *Server) readEmbeddedSub(ctx context.Context, m *catalog.Movie, t subTrack) ([]byte, error) {
	key := embSubKey{m.Source(), t.st.Index}
	s.mu.Lock()
	job := s.embSubs[key]
	if job == nil {
		if s.embSubs == nil || len(s.embSubs) >= maxEmbSubs {
			s.embSubs = map[embSubKey]*embSubJob{}
		}
		job = &embSubJob{done: make(chan struct{})}
		s.embSubs[key] = job
		go func() {
			defer close(job.done)
			rctx, cancel := context.WithTimeout(context.Background(), embSubReadTime)
			defer cancel()
			start := time.Now()
			job.data, job.err = s.extractSub(rctx, key.source, key.index)
			if job.err != nil {
				s.mu.Lock()
				if s.embSubs[key] == job {
					delete(s.embSubs, key) // the next request tries again
				}
				s.mu.Unlock()
				return
			}
			slog.Info("subtitle read out of the file", "title", m.DisplayTitle(), "lang", t.lang,
				"took", time.Since(start).Round(time.Millisecond))
		}()
	}
	s.mu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, embSubWait)
	defer cancel()
	select {
	case <-job.done:
		return job.data, job.err
	case <-wctx.Done():
		return nil, wctx.Err()
	}
}

// extractSub reads a subtitle out of a file; tests replace it.
func (s *Server) extractSub(ctx context.Context, file string, index int) ([]byte, error) {
	if s.ExtractSubtitle != nil {
		return s.ExtractSubtitle(ctx, file, index)
	}
	return stream.ExtractSubtitle(ctx, file, index)
}
