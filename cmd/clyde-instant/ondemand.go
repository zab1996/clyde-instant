package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/anime"
	"github.com/zab1996/clyde-instant/internal/budget"
	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/debrid"
	"github.com/zab1996/clyde-instant/internal/library"
	"github.com/zab1996/clyde-instant/internal/lru"
	"github.com/zab1996/clyde-instant/internal/pms"
	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/resolve"
	"github.com/zab1996/clyde-instant/internal/scrape"
	"github.com/zab1996/clyde-instant/internal/tmdb"
	"github.com/zab1996/clyde-instant/internal/webui"
)

// onDemand wires the catalogue to TMDB, the resolver and the debrid
// accounts, and is the web UI's App. Keys come from the settings store
// (config.json); the data dir also holds versions.json (cli_debrid's
// Scraping.versions) and settings.json (active Version, pinned and hidden
// titles).
type onDemand struct {
	dataDir  string
	cfg      *config.Store
	tmdb     *tmdb.Client
	resolver *resolve.Resolver
	lib      *library.Library
	status   func(ctx context.Context) webui.Status
	streams  func() []webui.StreamStatus

	mu       sync.Mutex
	versions map[string]rank.Version
	settings settings

	imageCache *lru.Cache[image] // posters and art, bounded (imageCacheBytes)
	subs       *subtitleHooks
}

type settings struct {
	ActiveVersion string `json:"active_version"`
	Pinned        []int  `json:"pinned"` // TMDB ids, newest first
	Hidden        []int  `json:"hidden"`
}

// imageCacheBytes bounds the poster cache: a big library is browsed, not
// held in memory (Plex apps cache images themselves).
const imageCacheBytes = 128 << 20

type image struct {
	data  []byte
	ctype string
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// writeJSON replaces a file atomically with the given mode.
func writeJSON(path string, v any, mode os.FileMode) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func setupOnDemand(ctx context.Context, dataDir string, cfg *config.Store, versionFlag string, cat *catalog.Catalog) (*onDemand, error) {
	od := &onDemand{dataDir: dataDir, cfg: cfg, imageCache: lru.New[image](imageCacheBytes), versions: map[string]rank.Version{}}
	od.subs = newSubtitleHooks(od)
	if err := readJSON(od.path("versions.json"), &od.versions); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if len(od.versions) == 0 {
		od.versions["Default"] = rank.Version{"max_resolution": "1080p", "resolution_wanted": "<=", "language_code": "en"}
	}
	if err := readJSON(od.path("settings.json"), &od.settings); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if versionFlag != "" && od.settings.ActiveVersion == "" {
		od.settings.ActiveVersion = versionFlag
	}
	if _, ok := od.versions[od.settings.ActiveVersion]; !ok {
		od.settings.ActiveVersion = firstName(od.versions)
	}

	od.tmdb = tmdb.New(od.key("tmdb"))
	if err := od.tmdb.SetCacheDir(od.path("tmdb")); err != nil {
		slog.Warn("tmdb disk cache off", "err", err)
	}
	od.resolver = resolve.New(scrape.NewTorrentio(), od.providers(), rank.Settings{FilterTrash: true, ExactTitlePasses: true})
	od.resolver.Sources = func() []scrape.Source { return buildSources(od.cfg.Get().ScraperList()) }
	od.resolver.KitsuID = anime.NewKitsu().ID
	od.lib = library.New(cat, od.tmdb)
	od.lib.Load(od.settings.Pinned, od.settings.Hidden)
	od.lib.OnChange = func(pinned, hidden []int) {
		od.mu.Lock()
		od.settings.Pinned, od.settings.Hidden = pinned, hidden
		err := od.saveSettingsLocked()
		od.mu.Unlock()
		if err != nil {
			slog.Warn("saving settings failed", "err", err)
		}
	}

	if od.key("tmdb") != "" {
		for _, m := range cat.Movies {
			if !m.Remote() || m.TMDBID == 0 {
				continue
			}
			t, err := od.tmdb.Movie(ctx, m.TMDBID)
			if err != nil {
				return nil, fmt.Errorf("tmdb %d: %w", m.TMDBID, err)
			}
			full := library.FromTMDB(m.ID, t)
			m.IMDbID, m.Title, m.Year, m.Runtime = full.IMDbID, full.Title, full.Year, full.Runtime
			m.Summary, m.Tagline, m.Released, m.Genres = full.Summary, full.Tagline, full.Released, full.Genres
			m.OriginalLanguage, m.PosterPath, m.ArtPath, m.Studio = full.OriginalLanguage, full.PosterPath, full.ArtPath, full.Studio
			m.SetStream("", catalog.Placeholder(m.Runtime))
		}
	} else {
		slog.Warn("no TMDB key: add one in the web UI (Settings) to browse TMDB")
	}
	slog.Info("on-demand ready", "version", od.settings.ActiveVersion, "accounts", len(od.providers()))
	return od, nil
}

func (od *onDemand) path(name string) string { return filepath.Join(od.dataDir, name) }

func firstName(m map[string]rank.Version) string {
	var names []string
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

func (od *onDemand) saveSettingsLocked() error {
	return writeJSON(od.path("settings.json"), od.settings, 0o600)
}

// providers builds debrid clients from the current keys.
func (od *onDemand) providers() []debrid.Provider {
	var ps []debrid.Provider
	if k := od.key("torbox"); k != "" {
		ps = append(ps, debrid.NewTorboxClient(k))
	}
	if k := od.key("realdebrid"); k != "" {
		ps = append(ps, debrid.NewRealDebridClient(k))
	}
	return ps
}

func (od *onDemand) catalog(cat *catalog.Catalog) pms.Library { return od.lib }

func (od *onDemand) activeVersion() (string, rank.Version) {
	od.mu.Lock()
	defer od.mu.Unlock()
	name := od.settings.ActiveVersion
	return name, od.versions[name]
}

// target is what the resolver searches for: the movie, or for an episode
// the show (title, year, IMDb id) plus season and episode.
func target(m *catalog.Movie) resolve.Movie {
	t := resolve.Movie{IMDbID: m.IMDbID, Title: m.Title, Year: m.Year, Runtime: m.Runtime,
		Genres: m.Genres, OriginalLanguage: m.OriginalLanguage}
	if m.IsEpisode() {
		t.Title, t.Year = m.Show.Title, m.Show.Year
		t.Season, t.Episode = m.Season, m.Number
		t.SeasonCounts, t.TVDBID = m.Show.SeasonCounts(), m.Show.TVDBID
		if m.Show.Anime {
			t.Anime, t.Absolute = true, m.Show.Absolute(m.Season, m.Number)
		}
	}
	return t
}

// browserTries bounds how many releases are probed for a browser before
// giving up (each costs a debrid add and a probe).
const browserTries = 4

func (od *onDemand) resolve(ctx context.Context, m *catalog.Movie) error {
	name, v := od.activeVersion()
	if v == nil {
		return fmt.Errorf("no active Version")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	class := pms.ClientClass(ctx)
	browser := class == compat.Browser && od.cfg.Get().Playback.DirectPlayOnly
	probe := func(ctx context.Context, res *resolve.Resolution) *catalog.MediaInfo {
		info, err := catalog.Probe(ctx, res.URL)
		if err != nil {
			slog.Warn("probe of resolved stream failed; using placeholder media", "movie", m.Title, "err", err)
			info = catalog.Placeholder(m.Runtime)
			info.Placeholder = false
		}
		if info.Size == 0 {
			info.Size = res.Size
		}
		return info
	}
	opts := resolve.Options{}
	var probed *catalog.MediaInfo
	if browser {
		// The Version's ranking narrowed to what a browser plays as it is,
		// each working link probed before it is taken.
		opts = resolve.Options{Key: " (browser)", MaxAccept: browserTries,
			Allow: func(title, file string) (bool, string, float64) { return compat.NameAllows(class, title, file) },
			Accept: func(ctx context.Context, res *resolve.Resolution) error {
				info := probe(ctx, res)
				if ok, why := compat.Playable(class, info); !ok {
					slog.Info("release not playable in a browser as it is; trying the next", "movie", m.Title, "release", res.Release, "why", why)
					return errors.New(why)
				}
				probed = info
				return nil
			}}
	}
	res, used, err := od.resolveWithFallback(ctx, target(m), name, v, opts)
	if err != nil {
		if browser {
			return fmt.Errorf("no release this browser can play directly (direct play only): %w", err)
		}
		return err
	}
	if used != name {
		slog.Info("played with the fallback Version", "title", m.Title, "version", name, "fallback", used)
	}
	info := probed
	if info == nil {
		info = probe(ctx, res)
	}
	m.SetStream(res.URL, info)
	m.SetOrigin(res.Release, res.Provider)
	m.SetPickedFor(map[bool]string{true: string(compat.Browser), false: ""}[browser])
	od.subs.resolved(m)
	slog.Info("playing", "movie", m.Title, "release", res.Release, "provider", res.Provider,
		"container", info.Container, "size", info.Size, "client", map[bool]string{true: "browser", false: "app"}[browser])
	return nil
}

// resolveWithFallback resolves with a Version and, when it plays nothing,
// with its fallback Versions (see resolve.Resolver.ResolveFallback).
func (od *onDemand) resolveWithFallback(ctx context.Context, m resolve.Movie, name string, v rank.Version, opts resolve.Options) (*resolve.Resolution, string, error) {
	lookup := func(n string) (rank.Version, bool) {
		od.mu.Lock()
		defer od.mu.Unlock()
		x, ok := od.versions[n]
		return x, ok
	}
	return od.resolver.ResolveFallback(ctx, m, name, v, lookup, opts)
}

// refresh is same-release failover: a fresh link for the release already
// playing, from any account or Usenet. A file of another size is refused:
// a direct-playing app has already read this file's index and offsets.
func (od *onDemand) refresh(ctx context.Context, m *catalog.Movie) error {
	release, _ := m.Origin()
	if release == "" {
		return fmt.Errorf("no release recorded")
	}
	name, v := od.activeVersion()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	res, err := od.resolver.Again(ctx, target(m), name, v, release)
	if err != nil {
		return err
	}
	if old := m.Info().Size; old > 0 && res.Size > 0 && res.Size != old {
		return fmt.Errorf("fresh link is a different file (%d bytes, playing %d)", res.Size, old)
	}
	m.SetStream(res.URL, m.Info())
	m.SetOrigin(res.Release, res.Provider)
	slog.Info("failover: fresh link", "movie", m.Title, "release", res.Release, "provider", res.Provider)
	return nil
}

func (od *onDemand) images(ctx context.Context, m *catalog.Movie, kind string) ([]byte, string, error) {
	path, size := m.PosterPath, "w500"
	if kind == "art" {
		path, size = m.ArtPath, "w1280"
	}
	if path == "" {
		return nil, "", fmt.Errorf("no image")
	}
	key := size + path
	if img, ok := od.imageCache.Get(key); ok {
		return img.data, img.ctype, nil
	}
	data, ctype, err := od.tmdb.Image(ctx, path, size)
	if err != nil {
		return nil, "", err
	}
	od.imageCache.Put(key, image{data, ctype}, int64(len(data)))
	return data, ctype, nil
}

// --- webui.App ------------------------------------------------------------

func (od *onDemand) Status(ctx context.Context) webui.Status {
	st := webui.Status{}
	if od.status != nil {
		st = od.status(ctx)
	}
	st.ActiveVersion, _ = od.activeVersion()
	keys := od.Keys()
	c := od.cfg.Get()
	usenet := false
	for _, p := range c.Usenet {
		usenet = usenet || p.Enabled
	}
	st.Providers = []webui.ProviderStatus{{Name: "TorBox", Configured: keys["torbox"]}, {Name: "Real-Debrid", Configured: keys["realdebrid"]},
		{Name: "Usenet", Configured: usenet}}
	st.Resolves = len(od.resolver.Records())
	st.Budget = budget.Default.Stats()
	return st
}

func (od *onDemand) Streams() []webui.StreamStatus {
	if od.streams == nil {
		return nil
	}
	return od.streams()
}

func (od *onDemand) Records() []resolve.Record                           { return od.resolver.Records() }
func (od *onDemand) Record(id int) (resolve.Record, bool)                { return od.resolver.Record(id) }
func (od *onDemand) Library() *library.Library                           { return od.lib }
func (od *onDemand) Resolve(ctx context.Context, m *catalog.Movie) error { return od.resolve(ctx, m) }

func (od *onDemand) Versions() (map[string]rank.Version, string) {
	od.mu.Lock()
	defer od.mu.Unlock()
	out := make(map[string]rank.Version, len(od.versions))
	for k, v := range od.versions {
		out[k] = v
	}
	return out, od.settings.ActiveVersion
}

func (od *onDemand) SaveVersion(name string, v rank.Version) error {
	if name == "" {
		return errors.New("a Version needs a name")
	}
	od.mu.Lock()
	defer od.mu.Unlock()
	od.versions[name] = v
	return writeJSON(od.path("versions.json"), od.versions, 0o600)
}

func (od *onDemand) DeleteVersion(name string) error {
	od.mu.Lock()
	defer od.mu.Unlock()
	if name == od.settings.ActiveVersion {
		return errors.New("the active Version cannot be deleted")
	}
	delete(od.versions, name)
	return writeJSON(od.path("versions.json"), od.versions, 0o600)
}

func (od *onDemand) SetActiveVersion(name string) error {
	od.mu.Lock()
	defer od.mu.Unlock()
	if _, ok := od.versions[name]; !ok {
		return fmt.Errorf("no Version %q", name)
	}
	od.settings.ActiveVersion = name
	return od.saveSettingsLocked()
}

func (od *onDemand) key(name string) string { return od.cfg.Get().Keys[name] }

func (od *onDemand) Keys() map[string]bool {
	out := map[string]bool{}
	for k, v := range od.cfg.Get().Keys {
		out[k] = v != ""
	}
	return out
}

func (od *onDemand) SetKey(name, value string) error {
	err := od.cfg.Update(func(c *config.Config) error {
		if value == "" {
			delete(c.Keys, name)
		} else {
			c.Keys[name] = value
		}
		return nil
	})
	if err != nil {
		return err
	}
	switch name {
	case "tmdb":
		od.tmdb.Key = value
	case "torbox", "realdebrid":
		od.resolver.SetProviders(od.providers())
	}
	return nil
}
