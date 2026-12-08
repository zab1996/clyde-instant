package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/lang"
	"github.com/zab1996/clyde-instant/internal/subtitles"
)

// playSubtitleWait is how long Play waits for a subtitle download before
// answering; a later download is still offered on the next request.
const playSubtitleWait = 4 * time.Second

type subtitleHooks struct {
	od  *onDemand
	svc *subtitles.Service

	mu       sync.Mutex
	inflight map[*catalog.Movie]chan struct{}
}

func newSubtitleHooks(od *onDemand) *subtitleHooks {
	return &subtitleHooks{od: od, inflight: map[*catalog.Movie]chan struct{}{},
		svc: &subtitles.Service{Dir: filepath.Join(od.dataDir, "subtitles"), Settings: func() config.Subtitles { return od.cfg.Get().Subs }}}
}

func (h *subtitleHooks) query(m *catalog.Movie) subtitles.Query {
	t := target(m)
	release, _ := m.Origin()
	return subtitles.Query{IMDbID: t.IMDbID, TMDBID: m.TMDBID, TVDBID: t.TVDBID, Title: t.Title, Year: t.Year,
		Season: t.Season, Episode: t.Episode, Release: release}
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
// in the background so Play only has to download. Nothing is downloaded.
func (h *subtitleHooks) resolved(m *catalog.Movie) {
	q := h.query(m)
	h.apply(m, h.svc.Cached(q))
	if !h.svc.Enabled() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		h.svc.Search(ctx, q, embedded(m, h.od.cfg.Get().Playback.DirectPlayOnly))
	}()
}

// playStarting downloads what is missing, waiting up to playSubtitleWait so
// the Play answer already lists it.
func (h *subtitleHooks) playStarting(ctx context.Context, m *catalog.Movie) {
	if !h.svc.Enabled() {
		return
	}
	h.mu.Lock()
	done, running := h.inflight[m]
	if !running {
		done = make(chan struct{})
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
			scs, err := h.svc.Fetch(fctx, h.query(m), embedded(m, h.od.cfg.Get().Playback.DirectPlayOnly))
			if err != nil {
				slog.Warn("subtitles", "title", m.Title, "err", err)
			}
			h.apply(m, scs)
		}()
	}
	h.mu.Unlock()
	t := time.NewTimer(playSubtitleWait)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		slog.Info("subtitle still downloading; offered on the next request", "title", m.Title)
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
			Release: sc.Release, HI: sc.HI, Path: sc.Path}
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
