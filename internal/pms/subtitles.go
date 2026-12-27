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

// inFileScriptWait bounds how long Plex Web's subtitle script waits for one
// of the file's own tracks.
const inFileScriptWait = 30 * time.Second

// subtitleScript is /subtitles/:/transcode/universal/start (direct play) and
// /video/:/transcode/universal/subtitles (a stream): Plex Web asks for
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
		// One of the file's own text tracks: from a downloaded subtitle in
		// its language, else read out of the file (inFileSub).
		t, ok := s.textSubInFile(r.Context(), m)
		if !ok {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), inFileScriptWait)
		defer cancel()
		srt, err := s.inFileSub(ctx, m, t)
		if err != nil {
			slog.Info("subtitle of the file's own not ready for the browser", "title", m.DisplayTitle(), "lang", t.lang, "err", err)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/x-ssa; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte(subtitles.ToASS(string(srt))))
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
	if !t.external && !t.forced {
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

// embSubReadTime bounds reading a subtitle out of a file; it goes on when
// the request that started it ends, and a later request gets it.
const (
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
// decision gave (embeddedSubKey); see inFileSub for where it comes from.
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
	if isRoku(r) {
		// Plex for Roku asks for every subtitle it was given a key for as
		// playback starts; only the one playing is got ready.
		if c, on := s.chosenSub(r.Context(), m); !on || c.id != t.id {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	s.serveInFileSub(w, r, m, t, ext)
}

// Getting one of the file's own tracks ready can take long (a download, or
// the whole file read). Players give up on a silent subtitle request long
// before that (ExoPlayer's read timeout is 8 s; Ether #191). A track not
// ready within inFileQuiet gets its answer started at once and a blank line
// every inFileKeepAlive until the cues arrive, as Ether does. Blank lines
// are allowed between WebVTT blocks and skipped by SRT readers.
var (
	inFileQuiet     = 2 * time.Second
	inFileKeepAlive = 4 * time.Second
)

// inFileMax bounds the whole wait for one of the file's own tracks.
const inFileMax = 10 * time.Minute

// serveInFileSub answers with one of the file's own text tracks in the
// format the request asks for (format=, or the address's extension).
func (s *Server) serveInFileSub(w http.ResponseWriter, r *http.Request, m *catalog.Movie, t subTrack, ext string) {
	format := strings.ToLower(r.URL.Query().Get("format"))
	if format == "" {
		format = strings.ToLower(ext)
	}
	ctx, cancel := context.WithTimeout(r.Context(), inFileMax)
	defer cancel()
	done := make(chan inFileResult, 1)
	go func() {
		data, err := s.inFileSub(ctx, m, t)
		done <- inFileResult{data, err}
	}()
	quiet := time.NewTimer(inFileQuiet)
	defer quiet.Stop()
	var got inFileResult
	select {
	case got = <-done:
	case <-r.Context().Done():
		return
	case <-quiet.C:
		if format == "ass" || format == "ssa" {
			// An ASS script must start with its header: no blank lines.
			select {
			case got = <-done:
			case <-ctx.Done():
				return
			}
			break
		}
		s.keepAliveSub(ctx, w, r, m, t, format, done)
		return
	}
	if got.err != nil {
		slog.Warn("subtitle of the file's own could not be got", "title", m.DisplayTitle(), "lang", t.lang, "err", got.err)
		http.NotFound(w, r)
		return
	}
	writeSubtitle(w, r, got.data, ext)
}

type inFileResult struct {
	data []byte
	err  error
}

// keepAliveSub starts the answer and keeps it open with blank lines until
// the track is ready, then sends its cues.
func (s *Server) keepAliveSub(ctx context.Context, w http.ResponseWriter, r *http.Request, m *catalog.Movie, t subTrack, format string,
	done <-chan inFileResult) {
	vtt := format == "webvtt" || format == "vtt"
	header, ctype := "\n", "text/srt; charset=utf-8"
	if vtt {
		header, ctype = "WEBVTT\n\n", "text/vtt; charset=utf-8"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	write := func(b string) bool {
		if _, err := w.Write([]byte(b)); err != nil {
			return false
		}
		if flusher != nil {
			flusher.Flush()
		}
		return true
	}
	slog.Info("subtitle of the file's own not ready: answer kept open", "title", m.DisplayTitle(), "lang", t.lang)
	if !write(header) {
		return
	}
	alive := time.NewTicker(inFileKeepAlive)
	defer alive.Stop()
	for {
		select {
		case got := <-done:
			if got.err != nil {
				slog.Warn("subtitle of the file's own could not be got", "title", m.DisplayTitle(), "lang", t.lang, "err", got.err)
				return
			}
			body := string(got.data)
			if vtt {
				body = vttCues(subtitles.ToVTT(body))
			}
			write(body)
			return
		case <-alive.C:
			if !write("\n") {
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

// vttCues drops a WebVTT header block (through its first blank line), for
// cues sent after a header that already went.
func vttCues(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if !strings.HasPrefix(text, "WEBVTT") {
		return text
	}
	_, cues, _ := strings.Cut(text, "\n\n")
	return cues
}

// inFileSub is one of the file's own text tracks as SRT: a downloaded
// subtitle in its language when there is one; else one downloaded now
// (seconds; started already by the decision, startLanguage); else the
// track read out of the file, which reads all of it (minutes for a remote
// file, once, then kept).
func (s *Server) inFileSub(ctx context.Context, m *catalog.Movie, t subTrack) ([]byte, error) {
	if t.forced {
		// A forced track has only the lines in other languages: a
		// downloaded subtitle would show every line.
		return s.readEmbeddedSub(ctx, m, t)
	}
	if data, ok := s.downloadedLike(ctx, m, t); ok {
		return data, nil
	}
	select {
	case <-s.startLanguage(m, t.lang):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if data, ok := s.downloadedLike(ctx, m, t); ok {
		return data, nil
	}
	return s.readEmbeddedSub(ctx, m, t)
}

// langMissFor is how long a language no provider had is not asked for
// again for a title.
const (
	langMissFor = 30 * time.Minute
	maxLangMiss = 1000
)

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
	if at, missed := s.langMiss[key]; missed && time.Since(at) < langMissFor {
		// Nothing found a moment ago: not asked again on every subtitle
		// request (a rendition asks once per segment).
		done := make(chan struct{})
		close(done)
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
		if !got {
			s.mu.Lock()
			if s.langMiss == nil || len(s.langMiss) >= maxLangMiss {
				s.langMiss = map[langFetchKey]time.Time{}
			}
			s.langMiss[key] = time.Now()
			s.mu.Unlock()
		}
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

// readEmbeddedSub reads t out of m's file once; requests wait for it until
// ctx ends.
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
	select {
	case <-job.done:
		return job.data, job.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// extractSub reads a subtitle out of a file; tests replace it.
func (s *Server) extractSub(ctx context.Context, file string, index int) ([]byte, error) {
	if s.ExtractSubtitle != nil {
		return s.ExtractSubtitle(ctx, file, index)
	}
	return stream.ExtractSubtitle(ctx, file, index)
}
