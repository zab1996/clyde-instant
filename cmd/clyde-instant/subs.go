package main

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/lang"
	"github.com/zab1996/clyde-instant/internal/pms"
	"github.com/zab1996/clyde-instant/internal/subtitles"
)

// playSubtitleWait is how long Play waits for a subtitle download before
// answering; a later download is still offered on the next request.
const playSubtitleWait = 4 * time.Second

// subtitleSearchWait is how long a details answer waits for the subtitle
// search of a title that just got its release.
const subtitleSearchWait = 5 * time.Second

type subtitleHooks struct {
	od  *onDemand
	svc *subtitles.Service

	mu        sync.Mutex
	inflight  map[*catalog.Movie]chan struct{} // downloads
	searching map[*catalog.Movie]chan struct{} // searches after resolving
	offers    map[string]storedOffer           // Plex subtitle search results
	offerSeq  int
}

func newSubtitleHooks(od *onDemand) *subtitleHooks {
	return &subtitleHooks{od: od, inflight: map[*catalog.Movie]chan struct{}{}, searching: map[*catalog.Movie]chan struct{}{}, offers: map[string]storedOffer{},
		svc: &subtitles.Service{Dir: filepath.Join(od.dataDir, "subtitles"), Settings: func() config.Subtitles { return od.cfg.Get().Subs }}}
}

// query is what to search for m. With a nil ctx it skips looking up
// TheTVDB's episode numbers (enough to find saved subtitles).
func (h *subtitleHooks) query(ctx context.Context, m *catalog.Movie) subtitles.Query {
	t := target(m)
	release, _ := m.Origin()
	q := subtitles.Query{IMDbID: t.IMDbID, TMDBID: m.TMDBID, TVDBID: t.TVDBID, Title: t.Title, Year: t.Year,
		Season: t.Season, Episode: t.Episode, Release: release}
	if ctx == nil {
		return q
	}
	if s, e, ok := h.od.orders.Alt(ctx, m); ok {
		// Subtitle sites number by TheTVDB's order; for anime TMDB's often
		// differs, so it is tried first there, last for other shows.
		q.AltSeason, q.AltEpisode, q.AltFirst = s, e, m.Show.Anime
	}
	return q
}

// embedded are the subtitle languages the release carries.
func embedded(m *catalog.Movie, directOnly bool) []string {
	var out []string
	if mi := m.Info(); mi != nil {
		for _, st := range mi.Streams {
			// Image subtitles (PGS, VobSub) do not count: with direct play
			// only they are hidden, and a downloaded SRT replaces them.
			if st.Type == 3 && st.Language != "" && st.Language != "und" && !(directOnly && compat.ImageSubtitle(st.Codec)) {
				out = append(out, st.Language)
			}
		}
	}
	return out
}

// resolved runs after a title gets a release (opening its page, or Play):
// subtitles already saved are offered at once, and providers are searched
// in the background so Play only has to download. Nothing is downloaded:
// what the search found is listed as pending and downloads when a player
// asks for it (see fetch).
func (h *subtitleHooks) resolved(m *catalog.Movie) {
	h.apply(m, h.svc.Cached(h.query(nil, m))) // saved files: no order lookup
	if !h.svc.Enabled() {
		return
	}
	done := make(chan struct{})
	h.mu.Lock()
	h.searching[m] = done
	h.mu.Unlock()
	go func() {
		defer func() {
			h.mu.Lock()
			if h.searching[m] == done {
				delete(h.searching, m)
			}
			h.mu.Unlock()
			close(done)
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		q, emb := h.query(ctx, m), embedded(m, h.od.cfg.Get().Playback.DirectPlayOnly)
		h.svc.Search(ctx, q, emb)
		h.mu.Lock()
		_, downloading := h.inflight[m]
		h.mu.Unlock()
		if !downloading { // a download running now lists its own result
			h.apply(m, withPending(h.svc.Cached(q), h.svc.Found(q, emb)))
		}
	}()
}

// searched waits for the search resolved started for m, if one runs: a
// details answer then lists what it found.
func (h *subtitleHooks) searched(ctx context.Context, m *catalog.Movie) {
	h.mu.Lock()
	done, running := h.searching[m]
	h.mu.Unlock()
	if !running {
		return
	}
	t := time.NewTimer(subtitleSearchWait)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	case <-ctx.Done():
	}
}

// withPending adds the languages found but not downloaded as pending
// subtitles, after the saved ones (the order apply keeps).
func withPending(have []subtitles.Sidecar, found []lang.Language) []subtitles.Sidecar {
	for _, l := range found {
		dup := false
		for _, h := range have {
			dup = dup || h.Lang.Code1 == l.Code1
		}
		if !dup {
			have = append(have, subtitles.Sidecar{Lang: l})
		}
	}
	return have
}

// start downloads what is missing for m, once at a time; the channel closes
// when it is done.
func (h *subtitleHooks) start(m *catalog.Movie) <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if done, running := h.inflight[m]; running {
		return done
	}
	done := make(chan struct{})
	h.inflight[m] = done
	go func() {
		defer func() {
			h.mu.Lock()
			delete(h.inflight, m)
			h.mu.Unlock()
			close(done)
		}()
		fctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		scs, err := h.svc.Fetch(fctx, h.query(fctx, m), embedded(m, h.od.cfg.Get().Playback.DirectPlayOnly))
		if err != nil {
			slog.Warn("subtitles", "title", m.Title, "err", err)
		}
		h.apply(m, scs)
	}()
	return done
}

// playStarting downloads what is missing, waiting up to playSubtitleWait so
// the Play answer already lists it.
func (h *subtitleHooks) playStarting(ctx context.Context, m *catalog.Movie) {
	if !h.svc.Enabled() {
		return
	}
	done := h.start(m)
	t := time.NewTimer(playSubtitleWait)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		slog.Info("subtitle still downloading; offered on the next request", "title", m.Title)
	case <-ctx.Done():
	}
}

// fetch downloads what is missing and waits for it (until ctx ends): a
// player asked for a pending subtitle's file.
func (h *subtitleHooks) fetch(ctx context.Context, m *catalog.Movie) {
	if !h.svc.Enabled() {
		return
	}
	select {
	case <-h.start(m):
	case <-ctx.Done():
	}
}

// apply offers the subtitles on the title and turns one on per the
// settings: only for audio in another language (default), always, never.
func (h *subtitleHooks) apply(m *catalog.Movie, scs []subtitles.Sidecar) {
	c := h.od.cfg.Get().Subs
	// The track that plays (in the Version's language, else the original), not
	// the file's first one: MULTi releases often start with another dub.
	audio := ""
	if mi := m.Info(); mi != nil {
		_, v, _ := h.od.activeVersion()
		want, _, _ := strings.Cut(v.String("language_code", ""), ",")
		if a := mi.AudioFor(strings.TrimSpace(want), m.OriginalLanguage); a != nil {
			audio = a.Language
		}
	}
	var out []catalog.Sidecar
	selected := false
	for _, sc := range scs {
		cs := catalog.Sidecar{Language: sc.Lang.Code1, Code2: sc.Lang.Code2, Name: sc.Lang.Name, Provider: sc.Provider,
			Release: sc.Release, HI: sc.HI, Path: sc.Path, Pending: sc.Path == ""}
		if !selected && len(c.Languages) > 0 && lang.Same(c.Languages[0], sc.Lang.Code1) {
			switch c.Select {
			case "always":
				cs.Selected = true
			case "never":
			default:
				cs.Selected = audio != "" && audio != "und" && !lang.Same(audio, sc.Lang.Code1)
			}
			selected = cs.Selected
		}
		out = append(out, cs)
	}
	m.SetSidecars(out)
}

// subtitleOn is the subtitle language the settings turn on for audio in
// audio: the first wanted language, always, never, or (by default) only when
// the audio is in another language.
func (h *subtitleHooks) subtitleOn(_ context.Context, audio string) string {
	c := h.od.cfg.Get().Subs
	if len(c.Languages) == 0 {
		return ""
	}
	want := c.Languages[0]
	switch c.Select {
	case "always":
		return want
	case "never":
		return ""
	}
	if audio != "" && audio != "und" && !lang.Same(audio, want) {
		return want
	}
	return ""
}

// forcedSubtitles: forced tracks are turned on unless the settings say
// subtitles never are.
func (h *subtitleHooks) forcedSubtitles() bool { return h.od.cfg.Get().Subs.Select != "never" }

// languages are the subtitle languages the settings want.
func (h *subtitleHooks) languages() []string {
	return append([]string(nil), h.od.cfg.Get().Subs.Languages...)
}

// refresh lists m's saved subtitles again, with what the last search found
// still pending.
func (h *subtitleHooks) refresh(q subtitles.Query, m *catalog.Movie) {
	h.apply(m, withPending(h.svc.Cached(q), h.svc.Found(q, embedded(m, h.od.cfg.Get().Playback.DirectPlayOnly))))
}

// fetchLanguage downloads a subtitle in one language for m though the file
// has that language: a player picked the file's own track, which it cannot
// get in time (pms.Server.FetchSubtitleLanguage).
func (h *subtitleHooks) fetchLanguage(ctx context.Context, m *catalog.Movie, code string) bool {
	q := h.query(ctx, m)
	sc, err := h.svc.FetchLanguage(ctx, q, code)
	if err != nil {
		slog.Warn("subtitles", "title", m.Title, "lang", code, "err", err)
	}
	if sc == nil {
		return false
	}
	h.refresh(q, m)
	return true
}

// offerLife is how long a search result can still be picked.
const offerLife = time.Hour

type storedOffer struct {
	m     *catalog.Movie
	q     subtitles.Query
	offer subtitles.Offer
	at    time.Time
}

// searchSubtitles is Plex's subtitle search (pms.Server.SearchSubtitles).
func (h *subtitleHooks) searchSubtitles(ctx context.Context, m *catalog.Movie, code string) []pms.SubtitleOffer {
	q := h.query(ctx, m)
	offers := h.svc.Offers(ctx, q, code)
	out := make([]pms.SubtitleOffer, 0, len(offers))
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, o := range h.offers {
		if time.Since(o.at) > offerLife {
			delete(h.offers, id)
		}
	}
	for _, o := range offers {
		h.offerSeq++
		id := strconv.Itoa(h.offerSeq)
		h.offers[id] = storedOffer{m: m, q: q, offer: o, at: time.Now()}
		out = append(out, pms.SubtitleOffer{ID: id, Provider: o.Provider, Release: o.Release, Language: o.Lang.Code1,
			HI: o.HI, Forced: o.Forced, Score: o.Score})
	}
	return out
}

// pickSubtitle downloads a search result the viewer picked
// (pms.Server.PickSubtitle).
func (h *subtitleHooks) pickSubtitle(ctx context.Context, m *catalog.Movie, id string) error {
	h.mu.Lock()
	o, ok := h.offers[id]
	h.mu.Unlock()
	if !ok || o.m.ID != m.ID {
		return errors.New("search result no longer known")
	}
	if _, err := h.svc.Take(ctx, o.q, o.offer); err != nil {
		return err
	}
	h.refresh(o.q, m)
	return nil
}

// uploadSubtitle saves a subtitle the owner uploaded in Plex Web
// (pms.Server.UploadSubtitle).
func (h *subtitleHooks) uploadSubtitle(ctx context.Context, m *catalog.Movie, code, name string, data []byte) error {
	q := h.query(ctx, m)
	if _, err := h.svc.Upload(q, code, name, data); err != nil {
		return err
	}
	h.refresh(q, m)
	return nil
}

// deleteSubtitle removes a saved subtitle (pms.Server.DeleteSubtitle).
func (h *subtitleHooks) deleteSubtitle(ctx context.Context, m *catalog.Movie, path string) error {
	q := h.query(ctx, m)
	if err := h.svc.Remove(q, path); err != nil {
		return err
	}
	h.refresh(q, m)
	return nil
}
