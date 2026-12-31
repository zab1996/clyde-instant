//go:build uipreview

package webui

// Preview serves the UI with sample data and no Plex sign-in, for working on
// its look (go run -tags uipreview ./cmd/uipreview). It is not in normal
// builds.

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/zab1996/clyde-instant/internal/budget"
	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/library"
	"github.com/zab1996/clyde-instant/internal/logbuf"
	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/resolve"
	"github.com/zab1996/clyde-instant/internal/tmdb"
)

type previewApp struct {
	versions map[string]rank.Version
	active   string
	keys     map[string]string
	lib      *library.Library
}

func (p *previewApp) Status(context.Context) Status {
	return Status{ServerName: "Clyde Instant", MachineID: "4f0c2b7e9d1a", Owner: "owner", TokenOK: true, ActiveVersion: p.active,
		Connections: []string{"http://192.0.2.10:32450", "https://instant.example.net"},
		Providers:   []ProviderStatus{{"Real-Debrid", true}, {"TorBox", false}, {"Usenet", true}},
		CacheUsed:   9 << 30, CacheMax: 32 << 30,
		Budget: []budget.Stat{{Name: "TMDB", Today: 1834, PerSecond: 20}, {Name: "Torrentio", Today: 61, PerSecond: 1},
			{Name: "Indexer NZBGeek", Today: 97, Daily: 100, PausedTill: time.Now().Add(5 * time.Hour), PausedWhy: "indexer reports 100 of 100 API hits used", Refused: 4},
			{Name: "Real-Debrid", Today: 140, PerSecond: 3}}}
}

func (p *previewApp) Streams() []StreamStatus {
	return []StreamStatus{{Title: "Dune: Part Two", Year: 2024, Product: "Plex for Windows", Device: "DESKTOP",
		Mode: "Direct play", State: "playing", Release: "Dune.Part.Two.2024.1080p.BluRay.x264-SPARKS", Provider: "Real-Debrid", Video: "1080p H.264",
		Audio: "DTS 5.1", PositionMs: 754000, DurationMs: 9960000, Bytes: 3 << 30, Rate: 6 << 20, Started: time.Now().Add(-12 * time.Minute), Remote: true},
		{Title: "Severance S02E03", Product: "Plex for Android (TV)", Device: "SHIELD", Mode: "Direct stream", State: "paused",
			Release: "Severance.S02E03.1080p.ATVP.WEB-DL.DDP5.1.H.264-NTb", Provider: "usenet", Video: "1080p H.264", Audio: "EAC3 5.1",
			PositionMs: 1200000, DurationMs: 2900000, Bytes: 900 << 20, Rate: 2 << 20, Started: time.Now().Add(-20 * time.Minute), Remote: true}}
}

func (p *previewApp) Plays(context.Context) []PlayStatus {
	now := time.Now()
	return []PlayStatus{
		{At: now.Add(-12 * time.Minute), Title: "Dune: Part Two", Year: 2024, User: "owner", Product: "Plex for Windows", Device: "DESKTOP",
			Release: "Dune.Part.Two.2024.1080p.BluRay.x264-SPARKS", Provider: "Real-Debrid", Remote: true, PositionMs: 754000, DurationMs: 9960000},
		{At: now.Add(-3 * time.Hour), Title: "Severance S02E02", Year: 2022, User: "friend", Product: "Plex for Android (TV)", Device: "SHIELD",
			Release: "Severance.S02E02.1080p.ATVP.WEB-DL.DDP5.1.H.264-NTb", Provider: "Usenet", Remote: true, PositionMs: 2850000, DurationMs: 2900000, Watched: true},
	}
}

func (p *previewApp) Records() []resolve.Record {
	now := time.Now()
	return []resolve.Record{
		{ID: 1, Movie: "Dune: Part Two", Year: 2024, Version: "1080p", At: now.Add(-12 * time.Minute), Took: 1800 * time.Millisecond,
			Scraped: 64, Chosen: "Dune.Part.Two.2024.1080p.BluRay.x264-SPARKS", Provider: "Real-Debrid",
			Ranked: []resolve.Ranked{{Title: "Dune.Part.Two.2024.1080p.BluRay.x264-SPARKS", SizeGB: 19.4, Score: rank.Breakdown{Total: 410}},
				{Title: "Dune.Part.Two.2024.1080p.WEB-DL.DDP5.1.Atmos.H.264-FLUX", SizeGB: 9.8, Score: rank.Breakdown{Total: 388}}},
			Rejected: []resolve.Rejected{{Title: "Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX", Reason: "Resolution mismatch (max: 1080p, wanted: <=)"},
				{Title: "Dune.Part.Two.2024.HDCAM", Reason: "Matched filter out: CAM"}},
			Attempts: []resolve.Attempt{{Release: "Dune.Part.Two.2024.1080p.BluRay.x264-SPARKS", Provider: "Real-Debrid"}}},
		{ID: 2, Movie: "Severance S02E03", Year: 2022, Version: "1080p", At: now.Add(-20 * time.Minute), Took: 4200 * time.Millisecond,
			Scraped: 31, Chosen: "Severance.S02E03.1080p.ATVP.WEB-DL.DDP5.1.H.264-NTb", Provider: "usenet"},
		{ID: 4, Movie: "Spider-Man: Brand New Day", Year: 2026, Version: "1080p", At: now.Add(-3 * time.Minute), Took: 3600 * time.Millisecond,
			Scraped: 2074, Chosen: "Spider-Man Brand New Day.2026.1080p-CJH.mp4", Provider: "Real-Debrid", Client: "browser",
			TopPick:    "Spider-Man.Brand.New.Day.2026.1080p.BluRay.DD+7.1.Atmos.x264-playHD",
			TopPickWhy: "Browser cannot play the audio (DD+)",
			Ranked: []resolve.Ranked{{Title: "Spider-Man Brand New Day.2026.1080p-CJH.mp4", SizeGB: 3.47, Score: rank.Breakdown{Total: 380}, Bonus: 80},
				{Title: "Spider-Man Brand New Day (2026) - 1080p - AAC - 12.7GB - HD", SizeGB: 12.7, Score: rank.Breakdown{Total: 416}, Bonus: 25}},
			Attempts: []resolve.Attempt{{Release: "Spider-Man Brand New Day.2026.1080p-CJH.mp4", Provider: "Real-Debrid"}}},
		{ID: 3, Movie: "Some Obscure Film", Year: 1974, Version: "1080p", At: now.Add(-2 * time.Hour), Took: 900 * time.Millisecond,
			Err: "no releases found yet"},
	}
}

func (p *previewApp) Record(id int) (resolve.Record, bool) {
	for _, r := range p.Records() {
		if r.ID == id {
			return r, true
		}
	}
	return resolve.Record{}, false
}
func (p *previewApp) Versions() (map[string]rank.Version, string) { return p.versions, p.active }
func (p *previewApp) SaveVersion(n string, v rank.Version) error  { p.versions[n] = v; return nil }
func (p *previewApp) RenameVersion(from, to string, v rank.Version) error {
	delete(p.versions, from)
	p.versions[to] = v
	return nil
}
func (p *previewApp) DeleteVersion(n string) error    { delete(p.versions, n); return nil }
func (p *previewApp) SetActiveVersion(n string) error { p.active = n; return nil }
func (p *previewApp) Library() *library.Library       { return p.lib }
func (p *previewApp) Pin(string, string) error        { return nil }
func (p *previewApp) Resolve(context.Context, *catalog.Movie) error {
	return nil
}
func (p *previewApp) Keys() map[string]bool {
	out := map[string]bool{}
	for k, v := range p.keys {
		out[k] = v != ""
	}
	return out
}
func (p *previewApp) SetKey(n, v string) error { p.keys[n] = v; return nil }

// Preview returns the UI over a settings store in dir, already signed in.
// setupDone false shows the setup wizard.
func Preview(dir string, setupDone bool) (http.Handler, error) {
	store, err := config.Open(dir+"/config.json", func() config.Config {
		c := config.Defaults(dir)
		c.SetupDone = setupDone
		c.Indexers = []config.Indexer{{ID: "geek", Name: "NZBGeek", URL: "https://api.nzbgeek.info", APIKey: "x", Enabled: true}}
		return c
	})
	if err != nil {
		return nil, err
	}
	app := &previewApp{versions: map[string]rank.Version{
		"1080p": {"max_resolution": "1080p", "resolution_wanted": "<=", "filter_out": []any{map[string]any{"pattern": "CAM", "source": "both"},
			map[string]any{"pattern": "(?-i:WEB-DL|WEB\\.(?:x264|H264))", "source": "realdebrid"}, map[string]any{"pattern": "HDCAM", "source": "nzb"}},
			"preferred_filter_in": []any{[]any{"REMUX", 100.0}}},
		"4K": {"max_resolution": "2160p", "resolution_wanted": "==", "enable_hdr": true}},
		active: "1080p", keys: map[string]string{"tmdb": "x", "realdebrid": "x", "torbox": "x"}}
	if key := os.Getenv("TMDB_KEY"); key != "" { // real catalogue rows
		tc := tmdb.New(key)
		if d := os.Getenv("TMDB_CACHE"); d != "" {
			_ = tc.SetCacheDir(d)
		}
		app.lib = library.New(catalog.New(), tc)
		app.lib.Load([]int{603, 27205}, nil)
	}
	ring := logbuf.New(500)
	log := slog.New(slog.NewTextHandler(ring, &slog.HandlerOptions{Level: slog.LevelDebug}))
	log.Info("clyde-instant listening", "addr", "0.0.0.0:32450")
	log.Debug("request", "method", "GET", "path", "/hubs/sections/1", "status", 200)
	log.Info("ranked releases", "movie", "The Simpsons", "version", "1080p", "scraped", 2074, "kept", 28)
	log.Warn("scraper failed", "scraper", "Comet_1", "err", "HTTP 503")
	log.Info("playing", "movie", "Simpsons Roasting on an Open Fire", "provider", "torbox", "client", "browser")
	log.Error("hls open failed", "err", "signal: killed")
	s := &Server{App: app, Config: store, MachineID: "4f0c2b7e9d1a", Claimed: func() bool { return true }, Logs: ring,
		Viewers: func(context.Context) ([]Viewer, error) {
			return []Viewer{{ID: "1", Name: "Owner"}, {ID: "2", Name: "Alex"}, {ID: "3", Name: "Sam", Friend: true}}, nil
		},
		Authorize: func(context.Context, string) (bool, error) { return true, nil }}
	h := s.Handler()
	const id = "preview"
	s.mu.Lock()
	s.sessions[sessionKey(id)] = time.Now().Add(365 * 24 * time.Hour)
	s.mu.Unlock()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.AddCookie(&http.Cookie{Name: sessionCookie, Value: id})
		h.ServeHTTP(w, r)
	}), nil
}
