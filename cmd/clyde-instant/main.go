// Command clyde-instant runs the Clyde Instant media server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zab1996/clyde-instant/internal/budget"
	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/fsutil"
	"github.com/zab1996/clyde-instant/internal/logbuf"
	"github.com/zab1996/clyde-instant/internal/markers"
	"github.com/zab1996/clyde-instant/internal/plextv"
	"github.com/zab1996/clyde-instant/internal/pms"
	"github.com/zab1996/clyde-instant/internal/sources"
	"github.com/zab1996/clyde-instant/internal/stream"
	"github.com/zab1996/clyde-instant/internal/usenet"
	"github.com/zab1996/clyde-instant/internal/watch"
	"github.com/zab1996/clyde-instant/internal/webui"
)

// seedFlags only fill config.json on the first run; afterwards the
// settings page owns these values.
var seedFlags = []string{"listen", "publish", "name", "plex-product"}

// logRing keeps recent log lines for the web UI's Logs page.
var logRing = logbuf.New(20000)

func main() {
	dataDir := flag.String("data", "data", "directory for state, settings and stream segments")
	catalogPath := flag.String("catalog", "catalog.json", "optional file of local movies shown beside the TMDB catalogue")
	listen := flag.String("listen", "0.0.0.0:32450", "first run only: address to serve the PMS protocol and web UI on")
	publish := flag.String("publish", "", "first run only: comma-separated URLs published to plex.tv (default: this machine's LAN address)")
	name := flag.String("name", "Clyde Instant", "first run only: server name shown in Plex apps")
	claim := flag.String("claim", os.Getenv("CLYDE_INSTANT_CLAIM"), "plex.tv/claim token (optional: the web UI claims the server when you sign in)")
	product := flag.String("plex-product", plextv.DefaultProduct, "first run only: product name registered with plex.tv (Plex apps only list \"Plex Media Server\")")
	versionName := flag.String("version", "1080p", "Version used to pick releases until one is chosen in the web UI")
	debug := flag.Bool("debug", false, "log every request")
	flag.Parse()

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	// The Logs page and shared logs always get the detail (debug); the
	// console only with -debug.
	slog.SetDefault(slog.New(logbuf.Tee(
		slog.NewTextHandler(logbuf.Redact(os.Stderr), &slog.HandlerOptions{Level: level}),
		slog.NewTextHandler(logRing, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	// The Logs page keeps what was logged before a restart or an update.
	if err := logRing.Persist(filepath.Join(*dataDir, "logs")); err != nil {
		slog.Warn("log file not kept; the Logs page starts empty after a restart", "err", err)
	}
	slog.Info("Clyde Instant started", "version", webui.AppVersion)

	seed := func() config.Config {
		c := config.Defaults(*dataDir)
		c.Server.Listen, c.Server.Name, c.Server.PlexProduct = *listen, *name, *product
		c.Server.Publish = splitList(*publish)
		if len(c.Server.Publish) == 0 {
			c.Server.Publish = defaultPublish(*listen)
		}
		// Keys from before the settings store.
		var old map[string]string
		if err := fsutil.ReadJSON(filepath.Join(*dataDir, "secrets.json"), &old); err == nil {
			for k, v := range old {
				c.Keys[k] = v
			}
			slog.Info("moved keys from secrets.json into config.json", "keys", len(old))
		}
		return c
	}
	if err := run(*dataDir, *catalogPath, *claim, *versionName, seed); err != nil {
		slog.Error("clyde-instant stopped", "err", err)
		os.Exit(1)
	}
}

func splitList(s string) []string {
	var out []string
	for _, u := range strings.Split(s, ",") {
		if u = strings.TrimSpace(u); u != "" {
			out = append(out, u)
		}
	}
	return out
}

func run(dataDir, catalogPath, claim, versionName string, seed func() config.Config) error {
	// NVIDIA compiles ffmpeg's CUDA filters on first use (~5 s); keep them
	// with the data so only the very first conversion pays it.
	if os.Getenv("CUDA_CACHE_PATH") == "" {
		_ = os.Setenv("CUDA_CACHE_PATH", filepath.Join(dataDir, "cache", "cuda"))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	if ok, err := webui.ApplyRestore(dataDir); err != nil {
		return fmt.Errorf("restoring the backup: %w", err)
	} else if ok {
		slog.Info("settings restored from a backup")
	}
	statePath := filepath.Join(dataDir, "state.json")
	st, err := loadState(statePath)
	if err != nil {
		return err
	}
	cfgPath := filepath.Join(dataDir, "config.json")
	_, statErr := os.Stat(cfgPath)
	cfgStore, err := config.Open(cfgPath, seed)
	if err != nil {
		return err
	}
	if statErr == nil {
		flag.Visit(func(f *flag.Flag) {
			for _, n := range seedFlags {
				if f.Name == n {
					slog.Warn("flag ignored: config.json exists, change it on the Settings page", "flag", "-"+n)
				}
			}
		})
	}
	cfg := cfgStore.Get()

	// Every outbound call goes through the request budget (rate limits,
	// daily caps, back-off on 429): see internal/budget.
	http.DefaultTransport = budget.Default.Wrap(http.DefaultTransport)
	if err := budget.Default.Load(filepath.Join(dataDir, "budget.json")); err != nil {
		slog.Warn("request budget counts not restored", "err", err)
	}
	go budget.Default.SaveEvery(ctx, 30*time.Second)
	defer func() {
		if err := budget.Default.Save(); err != nil {
			slog.Warn("request counts not saved", "err", err)
		}
	}()
	registerIndexers(nil, cfg.Indexers)

	own := &owner{path: statePath, st: st, tv: plextv.New(st.MachineID, pms.Version, cfg.Server.PlexProduct)}
	if statErr != nil && own.claimed() && len(cfg.Keys) > 0 {
		// An install from before the wizard: it is already set up.
		if err := cfgStore.Update(func(c *config.Config) error { c.SetupDone = true; return nil }); err != nil {
			return err
		}
	}
	if !own.claimed() && claim != "" {
		if err := own.claim(ctx, claim); err != nil {
			return err
		}
	}

	cat, err := catalog.Load(ctx, catalogPath)
	if err != nil {
		return err
	}
	dash, err := stream.NewManager(cfg.Storage.SegmentsDir)
	if err != nil {
		return err
	}
	defer dash.Close()
	hls, err := stream.NewHLS(cfg.Storage.SegmentsDir)
	if err != nil {
		return err
	}
	defer hls.Close()
	od, err := setupOnDemand(ctx, dataDir, cfgStore, versionName, cat)
	if err != nil {
		return err
	}
	un, err := newUsenetSource(ctx, cfgStore)
	if err != nil {
		return err
	}
	od.resolver.Usenet = un

	marks := markers.New()
	watched, err := watch.Open(filepath.Join(dataDir, "watch.json"), own.get().OwnerID)
	if err != nil {
		return err
	}
	defer watched.Flush()
	wl := newWatchlists(od.lib, st.MachineID)
	srv := &pms.Server{
		MachineID:             st.MachineID,
		FriendlyName:          cfg.Server.Name,
		OwnerName:             st.OwnerUsername,
		Catalog:               od.lib,
		TV:                    od.lib,
		Watch:                 watched,
		Streams:               dash,
		HLS:                   hls,
		Resolve:               od.resolve,
		PlayStarting:          od.subs.playStarting,
		FetchSubtitles:        od.subs.fetch,
		FetchSubtitleLanguage: od.subs.fetchLanguage,
		SearchSubtitles:       od.subs.searchSubtitles,
		PickSubtitle:          od.subs.pickSubtitle,
		SubtitlesSearched:     od.subs.searched,
		SubtitleOn:            od.subs.subtitleOn,
		SubtitleLanguages:     od.subs.languages,
		Watchlist:             wl.For,
		LibraryNames: func() (string, string) {
			c := cfgStore.Get().Server
			return c.MoviesName, c.TVName
		},
		LibraryRows: od.libraryRows(wl, watched, own.viewer, false),
		HomeRows:    od.libraryRows(wl, watched, own.viewer, true),
		Images:      od.images,
		PosterStamp: od.posterStamp,
		Refresh:     od.refresh,
		Outdated:    od.outdated,
		Markers: func(ctx context.Context, m *catalog.Movie) []markers.Marker {
			if m.IsEpisode() {
				return marks.ForEpisode(ctx, m.TMDBID, m.Season, m.Number, m.Info())
			}
			return marks.For(ctx, m.TMDBID, m.Info())
		},
		Authorize:           own.authorize,
		Viewer:              own.viewer,
		Account:             own.account,
		OwnerSubscription:   own.subscription,
		Webhooks:            own.webhooks,
		ShareFilters:        own.shareFilters,
		DirectPlayOnly:      func() bool { return cfgStore.Get().Playback.DirectPlayOnly },
		ConvertBrowserAudio: func() bool { return cfgStore.Get().Playback.ConvertBrowserAudio },
		VideoEncoder:        func() string { return cfgStore.Get().Playback.VideoEncoder },
		AudioLanguage:       od.audioLanguage,
		VersionFor:          od.versionName,
	}

	republish := make(chan struct{}, 1)
	rem := newRemote(dataDir, own.tv, func() string { return own.get().ServerToken })
	var startOnce sync.Once
	// online starts what needs a claimed server: plex.tv publishing, the
	// owner's watchlist and the token check.
	online := func() {
		startOnce.Do(func() {
			s := own.get()
			srv.SetIdentity(cfgStore.Get().Server.Name, s.OwnerUsername)
			own.subscription() // read the owner's Plex Pass now, not at the first app request
			go rem.keepCertificate(ctx, republish)
			own.tv.Sections = srv.Sections
			go own.tv.KeepPublished(ctx, s.ServerToken, func() (string, int, []string, bool) {
				c := cfgStore.Get()
				uris := c.Server.Publish
				if u := rem.publicURL(ctx, c.Server.RemotePort); u != "" && !slices.Contains(uris, u) {
					uris = append(slices.Clone(uris), u)
				}
				// The port plex.tv pairs with our public address: the one
				// forwarded on the router, as PMS registers it.
				port := listenPort(c.Server.Listen)
				if c.Server.RemotePort > 0 {
					port = c.Server.RemotePort
				}
				return c.Server.Name, port, uris, rem.secure()
			}, republish)
			od.lib.AddSource(sources.NewPlexWatchlist(s.ServerToken, s.MachineID))
			go confirmServerToken(ctx, own.tv, s.ServerToken)
		})
	}
	if own.claimed() {
		online()
	}

	od.status = func(ctx context.Context) webui.Status {
		s, c := own.get(), cfgStore.Get()
		out := webui.Status{ServerName: c.Server.Name, MachineID: s.MachineID, Owner: s.OwnerUsername,
			Connections: c.Server.Publish}
		out.CacheUsed, out.CacheMax = un.pool.CacheUsed()
		out.TokenOK = own.tokenAccepted(ctx)
		return out
	}
	od.streams = func() []webui.StreamStatus {
		var out []webui.StreamStatus
		for _, s := range srv.Sessions() {
			if s.AudioOut != "" {
				s.Audio += " → " + s.AudioOut
			}
			if s.VideoOut != "" {
				s.Video += " → " + s.VideoOut
			}
			out = append(out, webui.StreamStatus{Title: s.Title, Year: s.Year, Product: s.Product, Device: s.Device,
				Platform: s.Platform, Address: s.Address, Mode: s.Mode, State: s.State, Release: s.Release,
				Provider: providerLabel(s.Provider), Remote: s.Remote, Video: s.Video, Audio: s.Audio, PositionMs: s.PositionMs,
				DurationMs: s.DurationMs, Bytes: s.Bytes, Rate: s.Rate(), Started: s.Started})
		}
		return out
	}

	od.plays = func(ctx context.Context) []webui.PlayStatus {
		// Names may have to come from plex.tv; the page does not wait long.
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		names := map[int64]string{}
		var out []webui.PlayStatus
		for _, p := range srv.Plays() {
			if _, ok := names[p.UserID]; !ok {
				names[p.UserID] = own.account(ctx, p.UserID).Name
			}
			out = append(out, webui.PlayStatus{At: p.Started, Title: p.Title, Year: p.Year, User: names[p.UserID],
				Product: p.Product, Device: p.Device, Release: p.Release, Provider: providerLabel(p.Provider), Remote: p.Remote,
				PositionMs: p.PositionMs, DurationMs: p.DurationMs, Watched: p.Watched})
		}
		return out
	}

	lis := &listener{tls: rem.tlsConfig()}
	cfgStore.OnChange(func(old, cur config.Config) {
		registerIndexers(old.Indexers, cur.Indexers)
		if renamed(old, cur) {
			od.resolver.ForgetSearches()
		}
		if cur.Playback.ConvertBrowserAudio != old.Playback.ConvertBrowserAudio {
			od.browserRulesChanged()
		}
		if cur.Server.Name != old.Server.Name {
			srv.SetIdentity(cur.Server.Name, own.get().OwnerUsername)
		}
		if cur.Storage.SegmentsDir != old.Storage.SegmentsDir {
			if err := errors.Join(dash.SetDir(cur.Storage.SegmentsDir), hls.SetDir(cur.Storage.SegmentsDir)); err != nil {
				slog.Warn("segments folder", "err", err)
			}
		}
		if cur.Server.Name != old.Server.Name || cur.Server.MoviesName != old.Server.MoviesName ||
			cur.Server.TVName != old.Server.TVName || cur.Server.Listen != old.Server.Listen ||
			!slices.Equal(cur.Server.Publish, old.Server.Publish) || cur.Server.RemotePort != old.Server.RemotePort {
			select {
			case republish <- struct{}{}:
			default:
			}
		}
		if cur.Server.Listen != old.Server.Listen {
			// Answer the settings request first; it came in on the old address.
			go func() {
				time.Sleep(time.Second)
				if err := lis.Serve(cur.Server.Listen); err != nil {
					slog.Error("cannot listen on the new address; still on the old one", "addr", cur.Server.Listen, "err", err)
				}
			}()
		}
	})

	ui := &webui.Server{App: od, Authorize: own.ownerOnly, MachineID: st.MachineID, Config: cfgStore,
		SessionsPath: filepath.Join(dataDir, "ui_sessions.json"),
		Logs:         logRing,
		Diagnostics: func(context.Context) []string {
			var out []string
			versions, active := od.Versions()
			var names []string
			for n := range versions {
				names = append(names, n)
			}
			slices.Sort(names)
			out = append(out, fmt.Sprintf("Versions: %s · for everyone: %s", strings.Join(names, ", "), active))
			for _, ps := range un.pool.Stats() {
				out = append(out, "Usenet now: "+usenet.FormatLine(usenet.ProviderLine(ps)))
			}
			return out
		},
		Viewers:      own.viewers,
		DataDir:      dataDir,
		CheckUpdates: true,
		Restart: func() {
			slog.Info("restarting to restore a backup")
			go func() { time.Sleep(time.Second); stop() }()
		},
		Private: func() []string { return []string{own.get().ServerToken} },
		Claimed: own.claimed,
		Claim: func(ctx context.Context, userToken string) error {
			tok, err := own.tv.ClaimToken(ctx, userToken)
			if err != nil {
				return err
			}
			if err := own.claim(ctx, tok); err != nil {
				return err
			}
			online()
			return nil
		}}
	pmsHandler := srv.Handler()
	go srv.Sweep(ctx)
	go srv.SendWebhooks(ctx)
	root := http.NewServeMux()
	uiHandler := ui.Handler()
	root.Handle("/instant", uiHandler)
	root.Handle("/instant/", uiHandler)
	root.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !own.claimed() && r.URL.Path != "/identity" {
			if r.URL.Path == "/" || r.URL.Path == "/web" {
				http.Redirect(w, r, "/instant/", http.StatusFound)
				return
			}
			http.Error(w, "Clyde Instant is not set up yet: open /instant/ on this server", http.StatusServiceUnavailable)
			return
		}
		pmsHandler.ServeHTTP(w, r)
	}))
	lis.handler = root

	if err := lis.Serve(cfg.Server.Listen); err != nil {
		return err
	}
	if own.claimed() {
		slog.Info("clyde-instant listening", "addr", cfg.Server.Listen, "machine_id", st.MachineID, "movies", len(cat.Movies))
	} else {
		slog.Warn("clyde-instant is not set up: open the web UI to sign in with Plex and claim it",
			"url", "http://"+net.JoinHostPort(hostOrLocal(cfg.Server.Listen), strconv.Itoa(listenPort(cfg.Server.Listen)))+"/instant/")
	}
	<-ctx.Done()
	lis.Close()
	return nil
}
