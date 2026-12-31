package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"mime"
	"os"
	pathpkg "path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zab1996/clyde-instant/internal/anime"
	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/debrid"
	"github.com/zab1996/clyde-instant/internal/diskcache"
	"github.com/zab1996/clyde-instant/internal/fsutil"
	"github.com/zab1996/clyde-instant/internal/library"
	"github.com/zab1996/clyde-instant/internal/lru"
	"github.com/zab1996/clyde-instant/internal/pms"
	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/resolve"
	"github.com/zab1996/clyde-instant/internal/scrape"
	"github.com/zab1996/clyde-instant/internal/tmdb"
	"github.com/zab1996/clyde-instant/internal/tvdb"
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
	orders   *episodeOrders // TMDB -> TheTVDB episode numbers, for subtitles
	resolver *resolve.Resolver
	lib      *library.Library
	status   func(ctx context.Context) webui.Status
	streams  func() []webui.StreamStatus
	plays    func(ctx context.Context) []webui.PlayStatus

	mu       sync.Mutex
	versions map[string]rank.Version
	revision int // counts changes of the Versions or the active one
	settings settings

	notInBrowser *lru.Cache[string] // releases a browser cannot play, and why
	burnedSubs   *lru.Cache[string] // releases with other subtitles in the picture
	imageCache   *lru.Cache[image]  // posters and art in use, bounded (imageCacheBytes)
	imageDisk    *diskcache.Cache   // the same on disk, so a restart keeps them; nil when it cannot be made
	posterPause  atomic.Int64       // the poster service failed: not asked until then (unix)
	posterFailed atomic.Int32       // its failures in a row
	subs         *subtitleHooks
}

type settings struct {
	ActiveVersion string `json:"active_version"`
	Pinned        []int  `json:"pinned"` // TMDB ids, newest first
	Hidden        []int  `json:"hidden"`
}

// imageCacheBytes bounds the pictures kept in memory. On disk they are kept
// up to CLYDE_INSTANT_IMAGE_CACHE_MB (default 256: about 2,800 posters, or 920
// titles with their background), each until it was not used for
// CLYDE_INSTANT_IMAGE_CACHE_DAYS (default 30).
const (
	imageCacheBytes = 32 << 20
	imageDiskMB     = 256
	imageDiskDays   = 30
)

// envInt reads a whole number from the environment, def when unset or wrong.
func envInt(name string, def int) int {
	if v := os.Getenv(name); v != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
			return n
		}
		slog.Warn("not a whole number; using the default", "setting", name, "default", def)
	}
	return def
}

type image struct {
	data  []byte
	ctype string
}

func setupOnDemand(ctx context.Context, dataDir string, cfg *config.Store, versionFlag string, cat *catalog.Catalog) (*onDemand, error) {
	od := &onDemand{dataDir: dataDir, cfg: cfg, imageCache: lru.New[image](imageCacheBytes), notInBrowser: lru.New[string](5000), burnedSubs: lru.New[string](5000), versions: map[string]rank.Version{}}
	od.subs = newSubtitleHooks(od)
	if mb := envInt("CLYDE_INSTANT_IMAGE_CACHE_MB", imageDiskMB); mb > 0 {
		days := envInt("CLYDE_INSTANT_IMAGE_CACHE_DAYS", imageDiskDays)
		if d, err := diskcache.Open(od.path("images"), int64(mb)<<20, time.Duration(days)*24*time.Hour); err == nil {
			od.imageDisk = d
			go d.ExpireEvery(time.Hour, ctx.Done())
		} else {
			slog.Warn("pictures are not kept on disk", "err", err)
		}
	}
	if err := fsutil.ReadJSON(od.path("versions.json"), &od.versions); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if len(od.versions) == 0 {
		od.versions = rank.Defaults()
	}
	if err := fsutil.ReadJSON(od.path("settings.json"), &od.settings); err != nil && !errors.Is(err, os.ErrNotExist) {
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
	var perr error
	if od.resolver.Pins, perr = resolve.LoadPins(od.path("pins.json")); perr != nil {
		slog.Warn("pins.json unreadable; starting without pins", "err", perr)
	}
	od.resolver.Sources = func() []scrape.Source { return buildSources(od.cfg.Get().ScraperList()) }
	od.resolver.KitsuID = anime.NewKitsu().ID
	od.lib = library.New(cat, od.tmdb)
	od.lib.Zone = func() *time.Location { return od.cfg.Get().Zone() }
	tv := tvdb.New(func() string { return od.key("tvdb") })
	od.lib.AirTimes = tv.Airs
	od.orders = newEpisodeOrders(od.tmdb, tv)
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
				slog.Warn("no TMDB details for a title in catalog.json", "title", m.Title, "err", err)
				continue
			}
			full := library.FromTMDB(m.ID, t)
			m.IMDbID, m.Title, m.Year, m.Runtime = full.IMDbID, full.Title, full.Year, full.Runtime
			m.Summary, m.Tagline, m.Released, m.Genres = full.Summary, full.Tagline, full.Released, full.Genres
			m.OriginalLanguage, m.PosterPath, m.ArtPath, m.Studio = full.OriginalLanguage, full.PosterPath, full.ArtPath, full.Studio
			m.Cast, m.Directors, m.Writers = full.Cast, full.Directors, full.Writers
			m.SetStream("", catalog.Placeholder(m.Runtime))
		}
	} else {
		slog.Warn("no TMDB key: add one in the web UI (Settings) to browse TMDB")
	}
	slog.Info("on-demand ready", "version", od.settings.ActiveVersion, "accounts", len(od.providers()))
	return od, nil
}

func (od *onDemand) path(name string) string { return filepath.Join(od.dataDir, name) }

// firstName is the first Version by name, "" without any.
func firstName(m map[string]rank.Version) string {
	if len(m) == 0 {
		return ""
	}
	return slices.Min(slices.Collect(maps.Keys(m)))
}

func (od *onDemand) saveSettingsLocked() error {
	return fsutil.WriteJSON(od.path("settings.json"), od.settings)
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

// activeVersion is the Version titles are picked with, and the revision of
// the Versions it was read at.
func (od *onDemand) activeVersion() (name string, v rank.Version, revision int) {
	od.mu.Lock()
	defer od.mu.Unlock()
	name = od.settings.ActiveVersion
	return name, od.versions[name], od.revision
}

// versionFor is the Version of the viewer a request is for. At home: their
// own, else the active one. Away from home (pms.Away): their own away
// Version; else, for someone with their own Version, that one; else
// everyone's away Version; else as at home.
func (od *onDemand) versionFor(ctx context.Context) (name string, v rank.Version, revision int) {
	c := od.cfg.Get()
	id := ""
	if n := pms.ViewerID(ctx); n != 0 {
		id = strconv.FormatInt(n, 10)
	}
	var tries []string
	if pms.Away(ctx) {
		if id != "" {
			tries = append(tries, c.AwayVersions[id])
		}
		if id == "" || c.UserVersions[id] == "" {
			tries = append(tries, c.AwayVersions["*"])
		}
	}
	if id != "" {
		tries = append(tries, c.UserVersions[id])
	}
	od.mu.Lock()
	defer od.mu.Unlock()
	for _, n := range tries {
		if v, ok := od.versions[n]; ok && n != "" {
			return n, v, od.revision
		}
	}
	name = od.settings.ActiveVersion
	return name, od.versions[name], od.revision
}

// versionName is versionFor's name.
func (od *onDemand) versionName(ctx context.Context) string {
	name, _, _ := od.versionFor(ctx)
	return name
}

func (od *onDemand) version(name string) (rank.Version, bool) {
	od.mu.Lock()
	defer od.mu.Unlock()
	v, ok := od.versions[name]
	return v, ok
}

// outdated reports a title whose release was picked before the Versions
// changed: the same title may now get another.
func (od *onDemand) outdated(m *catalog.Movie) bool {
	od.mu.Lock()
	defer od.mu.Unlock()
	return m.Pick().Revision != od.revision
}

// audioLanguage is the language the viewer's Version prefers.
func (od *onDemand) audioLanguage(ctx context.Context) string {
	_, v, _ := od.versionFor(ctx)
	code, _, _ := strings.Cut(v.String("language_code", ""), ",")
	return strings.TrimSpace(code)
}

// browserRulesChanged: browsers can now play other releases than before.
func (od *onDemand) browserRulesChanged() {
	od.notInBrowser.Clear()
	od.mu.Lock()
	defer od.mu.Unlock()
	od.versionsChangedLocked()
}

// versionsChangedLocked makes every title be picked again when next opened.
// Searches are cached, so this asks no scraper or indexer.
func (od *onDemand) versionsChangedLocked() {
	od.revision++
	od.resolver.ForgetPicks()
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

// silentTries is how many releases whose name does not tell their audio may
// turn out unplayable in a browser before the others are left for last: a
// film's web releases mostly come from the same source, with the same audio.
const silentTries = 1

// fitTries is how many opened files may turn out not to fit a player
// before it is converted instead.
const fitTries = 3

// browserKey keeps a browser's picks apart from the apps' in the resolver.
const browserKey = " (browser)"

// notOutYet says why a film cannot be played yet: it has no digital or disc
// release (TMDB, by Clyde's rules: library.AvailableFrom). Releases of a film
// only in cinemas are cams, whatever their names claim ("WEB-DL"), so none
// is searched for. Episodes show from their air time and are not held here.
func notOutYet(m *catalog.Movie, now time.Time) error {
	if m.Show != nil || m.AvailableFrom == "" {
		return nil
	}
	if m.AvailableFrom <= now.AddDate(0, 0, library.EarlyDays).Format("2006-01-02") {
		return nil
	}
	return fmt.Errorf("%s is not out to stream or buy yet (expected around %s): copies now are cinema recordings", m.Title, m.AvailableFrom)
}

func (od *onDemand) resolve(ctx context.Context, m *catalog.Movie) error {
	if err := notOutYet(m, time.Now().In(od.cfg.Get().Zone())); err != nil {
		slog.Info("not playing", "title", m.DisplayTitle(), "reason", err)
		return err
	}
	name, v, revision := od.versionFor(ctx)
	if v == nil {
		return fmt.Errorf("no active Version")
	}
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	class := pms.ClientClass(ctx)
	play := od.cfg.Get().Playback
	browser, convert := class == compat.Browser && play.DirectPlayOnly, play.ConvertBrowserAudio
	probe := func(ctx context.Context, res *resolve.Resolution) *catalog.MediaInfo {
		began := time.Now()
		info, err := catalog.Probe(ctx, res.URL)
		slog.Info("probed", "title", m.DisplayTitle(), "provider", res.Provider, "took", time.Since(began).Round(time.Millisecond))
		if err != nil {
			slog.Warn("probe of resolved stream failed; using placeholder media", "title", m.DisplayTitle(), "err", err)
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
	silent, leftOut := 0, false
	if browser {
		// The Version's ranking narrowed to what a browser plays as it is,
		// each working link probed before it is taken.
		opts = resolve.Options{Key: browserKey, MaxAccept: browserTries,
			Allow: func(title, file string) (bool, string, float64) {
				return compat.NameAllows(class, title, file, convert)
			},
			Accept: func(ctx context.Context, res *resolve.Resolution) error {
				info := probe(ctx, res)
				if ok, why := compat.Playable(class, info, info.AudioFor(od.audioLanguage(ctx), m.OriginalLanguage), convert); !ok {
					slog.Info("release not playable in a browser as it is; trying the next", "title", m.DisplayTitle(), "release", res.Release, "why", why)
					od.notInBrowser.Put(res.Release, why, 1)
					if !compat.SaysPlayable(res.Release, "") {
						silent++
					}
					return errors.New(why)
				}
				probed = info
				return nil
			},
			Skip: func(title, file string) string {
				if why, known := od.notInBrowser.Get(title); known {
					return "known not to play in a browser (" + why + ")"
				}
				if !convert && silent >= silentTries && !compat.SaysPlayable(title, file) {
					leftOut = true
					return "the name does not say AAC, and others like it were not"
				}
				return ""
			}}
	}
	fit, fitted := pms.FitOf(ctx)
	if fitted {
		// A player asked for less than the original, or cannot decode it:
		// the Version's ranking narrowed to releases it takes as they are,
		// each opened file checked (pms/swap.go).
		opts = resolve.Options{Key: fit.Key(), MaxAccept: fitTries,
			Fits: func(rel *rank.Release) string { return fit.Release(rel.Title, rel.Parsed.Resolution, rel.BitrateK) },
			Accept: func(ctx context.Context, res *resolve.Resolution) error {
				info := probe(ctx, res)
				if why := fit.Media(info); why != "" {
					slog.Info("release does not fit the player; trying the next", "title", m.DisplayTitle(), "release", res.Release, "why", why)
					return errors.New(why)
				}
				probed = info
				return nil
			}}
	}
	opts = od.noBurnedSubs(ctx, opts, probe, &probed)
	res, used, err := od.resolver.ResolveFallback(ctx, target(m), name, v, od.version, opts)
	if err != nil && leftOut && ctx.Err() == nil {
		silent = math.MinInt // nothing else plays: try them after all
		res, used, err = od.resolver.ResolveFallback(ctx, target(m), name, v, od.version, opts)
	}
	if err != nil {
		if browser {
			return fmt.Errorf("no release this browser can play directly (direct play only): %w", err)
		}
		return err
	}
	if used != name {
		slog.Info("played with the fallback Version", "title", m.DisplayTitle(), "version", name, "fallback", used)
	}
	info := probed
	if info == nil {
		info = probe(ctx, res)
	}
	m.SetStream(res.URL, info)
	m.SetOrigin(res.Release, res.Provider)
	pick, client := catalog.Pick{Asked: name, Version: used, Revision: revision, OptsKey: opts.Key}, "app"
	if browser {
		pick.Client, client = string(compat.Browser), "browser"
	}
	if fitted {
		client = "app" + fit.Key()
	}
	m.SetPick(pick)
	od.subs.resolved(m)
	slog.Info("ready to play", "title", m.DisplayTitle(), "release", res.Release, "provider", res.Provider,
		"container", info.Container, "size", info.Size, "client", client, "took", time.Since(start).Round(time.Millisecond))
	return nil
}

// burnedTries is how many releases with other subtitles in the picture may
// be turned down before one plays anyway.
const burnedTries = 3

// noBurnedSubs adds to opts: a release whose name announces subtitles in
// another language than the viewer's ("NL Subs", "KORSUB", "HC") is probed
// before it is taken, and turned down when its file holds no such track:
// they are in the picture, and nothing turns them off. Others are not
// probed here (the play probes them as before).
func (od *onDemand) noBurnedSubs(ctx context.Context, opts resolve.Options, probe func(context.Context, *resolve.Resolution) *catalog.MediaInfo, probed **catalog.MediaInfo) resolve.Options {
	want := od.audioLanguage(ctx)
	accept, skip := opts.Accept, opts.Skip
	turned := 0
	opts.Accept = func(ctx context.Context, res *resolve.Resolution) error {
		if accept != nil {
			if err := accept(ctx, res); err != nil {
				return err
			}
		}
		if _, ok := compat.SubsInName(res.Release); !ok || turned >= burnedTries {
			return nil
		}
		info := *probed
		if info == nil {
			info = probe(ctx, res)
		}
		if why := compat.BurnedSubs(res.Release, info, want); why != "" {
			slog.Info("release has subtitles in the picture; trying the next", "release", res.Release, "why", why)
			od.burnedSubs.Put(res.Release, why, 1)
			*probed = nil
			turned++
			return errors.New(why)
		}
		*probed = info
		return nil
	}
	opts.Skip = func(title, file string) string {
		if skip != nil {
			if why := skip(title, file); why != "" {
				return why
			}
		}
		if why, known := od.burnedSubs.Get(title); known && turned < burnedTries {
			return "known: " + why
		}
		return ""
	}
	return opts
}

// refresh is same-release failover: a fresh link for the release already
// playing, from any account or Usenet. A file of another size is refused:
// a direct-playing app has already read this file's index and offsets.
func (od *onDemand) refresh(ctx context.Context, m *catalog.Movie) error {
	release, _ := m.Origin()
	if release == "" {
		return fmt.Errorf("no release recorded")
	}
	// The Version and kind of client it was picked for: another Version's
	// filters may not let this release through at all.
	pick, optsKey := m.Pick(), ""
	v, ok := od.version(pick.Version)
	if !ok {
		pick.Version, v, _ = od.activeVersion()
	}
	if pick.OptsKey != "" {
		optsKey = pick.OptsKey
	} else if pick.Client == string(compat.Browser) {
		optsKey = browserKey
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	// A Usenet copy that failed is left out: another copy of the same
	// release takes over (same size, so the player's offsets still hold).
	od.resolver.Broke(m.StreamURL())
	res, err := od.resolver.Again(ctx, target(m), pick.Version, v, optsKey, release)
	if err != nil {
		return err
	}
	if old := m.Info().Size; old > 0 && res.Size > 0 && res.Size != old {
		return fmt.Errorf("fresh link is a different file (%d bytes, playing %d)", res.Size, old)
	}
	m.SetStream(res.URL, m.Info())
	m.SetOrigin(res.Release, res.Provider)
	slog.Info("failover: fresh link", "title", m.DisplayTitle(), "release", res.Release, "provider", res.Provider)
	return nil
}

func (od *onDemand) images(ctx context.Context, m *catalog.Movie, kind string) ([]byte, string, error) {
	path, size := m.PosterPath, "w500"
	if kind == "art" {
		path, size = m.ArtPath, "w1280"
	} else if data, ok := od.servicePoster(ctx, m); ok {
		return data, "image/jpeg", nil
	}
	if path == "" {
		return nil, "", fmt.Errorf("no image")
	}
	key := size + path
	if img, ok := od.imageCache.Get(key); ok {
		return img.data, img.ctype, nil
	}
	ctype := mime.TypeByExtension(pathpkg.Ext(path))
	if od.imageDisk != nil && ctype != "" {
		if data, ok := od.imageDisk.Get(key); ok {
			od.imageCache.Put(key, image{data, ctype}, int64(len(data)))
			return data, ctype, nil
		}
	}
	data, ctype, err := od.tmdb.Image(ctx, path, size)
	if err != nil {
		return nil, "", err
	}
	od.imageCache.Put(key, image{data, ctype}, int64(len(data)))
	if od.imageDisk != nil && mime.TypeByExtension(pathpkg.Ext(path)) != "" {
		od.imageDisk.Put(key, data)
	}
	return data, ctype, nil
}
