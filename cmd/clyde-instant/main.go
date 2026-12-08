// Command clyde-instant runs the Clyde Instant media server.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zab1996/clyde-instant/internal/budget"
	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/library"
	"github.com/zab1996/clyde-instant/internal/logbuf"
	"github.com/zab1996/clyde-instant/internal/markers"
	"github.com/zab1996/clyde-instant/internal/plextv"
	"github.com/zab1996/clyde-instant/internal/pms"
	"github.com/zab1996/clyde-instant/internal/sources"
	"github.com/zab1996/clyde-instant/internal/stream"
	"github.com/zab1996/clyde-instant/internal/watch"
	"github.com/zab1996/clyde-instant/internal/webui"
)

// state is what Clyde Instant keeps between runs. It holds the server's plex.tv
// token, so it is written owner-only.
type state struct {
	MachineID     string `json:"machine_id"`
	ServerToken   string `json:"server_token,omitempty"`
	OwnerID       int64  `json:"owner_id,omitempty"`
	OwnerUsername string `json:"owner_username,omitempty"`
}

func loadState(path string) (*state, error) {
	st := &state{}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(raw, st); err != nil {
			return nil, err
		}
	}
	if st.MachineID == "" {
		b := make([]byte, 20)
		rand.Read(b)
		st.MachineID = hex.EncodeToString(b)
	}
	return st, saveState(path, st)
}

func saveState(path string, st *state) error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

// seedFlags only fill config.json on the first run; afterwards the
// settings page owns these values.
var seedFlags = []string{"listen", "publish", "name", "plex-product"}

// logRing keeps recent log lines for the web UI's Logs page.
var logRing = logbuf.New(5000)

func main() {
	dataDir := flag.String("data", "data", "directory for state, settings and stream segments")
	catalogPath := flag.String("catalog", "catalog.json", "optional file of local movies shown beside the TMDB catalogue")
	listen := flag.String("listen", "0.0.0.0:32450", "first run only: address to serve the PMS protocol and web UI on")
	publish := flag.String("publish", "", "first run only: comma-separated URLs published to plex.tv (default: this machine's LAN address)")
	name := flag.String("name", "Clyde Instant", "first run only: server name shown in Plex apps")
	claim := flag.String("claim", os.Getenv("CLYDE_INSTANT_CLAIM"), "plex.tv/claim token (optional: the web UI claims the server when you sign in)")
	product := flag.String("plex-product", plextv.DefaultProduct, "first run only: product name registered with plex.tv (Plex apps only list \"Plex Media Server\")")
	versionName := flag.String("version", "1080p", "cli_debrid Version used to pick releases until one is chosen in the web UI")
	debug := flag.Bool("debug", false, "log every request")
	flag.Parse()

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(io.MultiWriter(logbuf.Redact(os.Stderr), logRing), &slog.HandlerOptions{Level: level})))

	seed := func() config.Config {
		c := config.Defaults(*dataDir)
		c.Server.Listen, c.Server.Name, c.Server.PlexProduct = *listen, *name, *product
		c.Server.Publish = splitList(*publish)
		if len(c.Server.Publish) == 0 {
			c.Server.Publish = defaultPublish(*listen)
		}
		// Keys from before the settings store.
		var old map[string]string
		if err := readJSON(filepath.Join(*dataDir, "secrets.json"), &old); err == nil {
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

// defaultPublish is what clients are told to connect to: the LAN address
// (when listening on all interfaces) and loopback, on the listen port.
func defaultPublish(listen string) []string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return nil
	}
	var out []string
	if host == "" || host == "0.0.0.0" || host == "::" {
		if ip := lanIP(); ip != "" {
			out = append(out, "http://"+net.JoinHostPort(ip, port))
		}
		host = "127.0.0.1"
	}
	return append(out, "http://"+net.JoinHostPort(host, port))
}

// lanIP is this machine's address on the network that holds the default
// route. Connecting a UDP socket sends nothing; it only picks the route.
// Falls back to any private IPv4 address that is not a container bridge.
func lanIP() string {
	if c, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		defer c.Close()
		if a, ok := c.LocalAddr().(*net.UDPAddr); ok && a.IP.IsPrivate() {
			return a.IP.String()
		}
	}
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || strings.HasPrefix(ifc.Name, "docker") ||
			strings.HasPrefix(ifc.Name, "br-") || strings.HasPrefix(ifc.Name, "veth") {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
				return n.IP.String()
			}
		}
	}
	return ""
}

func listenPort(listen string) int {
	if _, p, err := net.SplitHostPort(listen); err == nil {
		if n, err := strconv.Atoi(p); err == nil {
			return n
		}
	}
	return 32400
}

// owner holds the claim state, which changes once when setup claims the
// server.
type owner struct {
	path string
	tv   *plextv.Client

	mu sync.Mutex
	st *state
}

func (o *owner) get() state {
	o.mu.Lock()
	defer o.mu.Unlock()
	return *o.st
}

func (o *owner) claimed() bool { return o.get().ServerToken != "" }

func (o *owner) claim(ctx context.Context, claimToken string) error {
	acct, err := o.tv.Claim(ctx, claimToken)
	if err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	// Save before anything else: a claim token works once, and plex.tv
	// only accepts the new server token a few seconds later.
	o.st.ServerToken, o.st.OwnerID, o.st.OwnerUsername = acct.Token, acct.ID, acct.Username
	if err := saveState(o.path, o.st); err != nil {
		return err
	}
	slog.Info("claimed by plex.tv account", "owner_id", acct.ID)
	return nil
}

// ownerOnly allows the server token and the owner's account (the web UI).
// Before the server is claimed nobody is authorised.
func (o *owner) ownerOnly(ctx context.Context, token string) (bool, error) {
	st := o.get()
	if st.ServerToken == "" {
		return false, nil
	}
	if token == st.ServerToken {
		return true, nil
	}
	id, err := o.tv.UserID(ctx, token)
	return err == nil && id != 0 && id == st.OwnerID, err
}

// authorize is who may use the server from Plex apps: the owner and the
// owner's Plex Home members (each with their own watch history).
func (o *owner) authorize(ctx context.Context, token string) (bool, error) {
	if ok, err := o.ownerOnly(ctx, token); ok || err != nil {
		return ok, err
	}
	st := o.get()
	id, err := o.tv.UserID(ctx, token)
	if err != nil || id == 0 {
		return false, err
	}
	home, err := o.tv.HomeUsers(ctx, st.ServerToken)
	if err != nil {
		return false, err
	}
	_, ok := home[id]
	return ok, nil
}

// viewers are the accounts that may use the server: the owner first, then
// the Plex Home members by name.
func (o *owner) viewers(ctx context.Context) ([]webui.Viewer, error) {
	st := o.get()
	if st.ServerToken == "" {
		return nil, nil
	}
	out := []webui.Viewer{{ID: strconv.FormatInt(st.OwnerID, 10), Name: st.OwnerUsername}}
	home, err := o.tv.HomeUsers(ctx, st.ServerToken)
	for id, name := range home {
		if id != st.OwnerID {
			out = append(out, webui.Viewer{ID: strconv.FormatInt(id, 10), Name: name})
		} else if name != "" {
			out[0].Name = name
		}
	}
	sort.Slice(out[1:], func(i, j int) bool { return strings.ToLower(out[i+1].Name) < strings.ToLower(out[j+1].Name) })
	return out, err
}

// viewer is the account a token belongs to; the server token is the owner.
func (o *owner) viewer(ctx context.Context, token string) int64 {
	st := o.get()
	if token == st.ServerToken {
		return st.OwnerID
	}
	if id, err := o.tv.UserID(ctx, token); err == nil {
		return id
	}
	return 0
}

func run(dataDir, catalogPath, claim, versionName string, seed func() config.Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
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
	registerIndexers(cfg.Indexers)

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
	streams, err := stream.NewManager(cfg.Storage.SegmentsDir)
	if err != nil {
		return err
	}
	hls, err := stream.NewHLS(cfg.Storage.SegmentsDir)
	if err != nil {
		return err
	}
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
	wl := newWatchlists(func() *library.Library { return od.lib }, st.MachineID)
	srv := &pms.Server{
		MachineID:    st.MachineID,
		FriendlyName: cfg.Server.Name,
		OwnerName:    st.OwnerUsername,
		Catalog:      od.catalog(cat),
		TV:           od.lib,
		Watch:        watched,
		Streams:      streams,
		HLS:          hls,
		Resolve:      od.resolve,
		PlayStarting: od.subs.playStarting,
		Watchlist:    wl.For,
		LibraryRows:  od.libraryRows(wl, own.viewer),
		Images:       od.images,
		Refresh:      od.refresh,
		Markers: func(ctx context.Context, m *catalog.Movie) []markers.Marker {
			if m.IsEpisode() {
				return marks.ForEpisode(ctx, m.TMDBID, m.Season, m.Number, m.Info())
			}
			return marks.For(ctx, m.TMDBID, m.Info())
		},
		Authorize:      own.authorize,
		Viewer:         own.viewer,
		DirectPlayOnly: func() bool { return cfgStore.Get().Playback.DirectPlayOnly },
	}

	republish := make(chan struct{}, 1)
	var startOnce sync.Once
	// online starts what needs a claimed server: plex.tv publishing, the
	// owner's watchlist and the token check.
	online := func() {
		startOnce.Do(func() {
			s := own.get()
			srv.SetIdentity(cfgStore.Get().Server.Name, s.OwnerUsername)
			go own.tv.KeepPublished(ctx, s.ServerToken, func() (string, int, []string) {
				c := cfgStore.Get()
				return c.Server.Name, listenPort(c.Server.Listen), c.Server.Publish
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
		if s.ServerToken != "" {
			cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			out.TokenOK = own.tv.CheckServerToken(cctx, s.ServerToken) == nil
		}
		return out
	}
	od.streams = func() []webui.StreamStatus {
		var out []webui.StreamStatus
		for _, s := range srv.Sessions() {
			out = append(out, webui.StreamStatus{Title: s.Title, Year: s.Year, Product: s.Product, Device: s.Device,
				Platform: s.Platform, Address: s.Address, Mode: s.Mode, State: s.State, Release: s.Release,
				Provider: providerLabel(s.Provider), Remote: s.Remote, Video: s.Video, Audio: s.Audio, PositionMs: s.PositionMs,
				DurationMs: s.DurationMs, Bytes: s.Bytes, Rate: s.Rate(), Started: s.Started})
		}
		return out
	}

	lis := &listener{}
	cfgStore.OnChange(func(old, cur config.Config) {
		registerIndexers(cur.Indexers)
		if renamed(old, cur) {
			od.resolver.ForgetSearches()
		}
		if cur.Server.Name != old.Server.Name {
			srv.SetIdentity(cur.Server.Name, own.get().OwnerUsername)
		}
		if cur.Storage.SegmentsDir != old.Storage.SegmentsDir {
			if err := streams.SetDir(cur.Storage.SegmentsDir); err != nil {
				slog.Warn("segments folder", "err", err)
			}
			hls.SetDir(cur.Storage.SegmentsDir)
		}
		if cur.Server.Name != old.Server.Name || cur.Server.Listen != old.Server.Listen ||
			strings.Join(cur.Server.Publish, ",") != strings.Join(old.Server.Publish, ",") {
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
		Viewers:      own.viewers,
		Private:      func() []string { return []string{own.get().ServerToken} },
		Claimed:      own.claimed,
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
	root := http.NewServeMux()
	root.Handle("/instant", ui.Handler())
	root.Handle("/instant/", ui.Handler())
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

func hostOrLocal(listen string) string {
	host, _, _ := net.SplitHostPort(listen)
	if host == "" || host == "0.0.0.0" || host == "::" {
		return "127.0.0.1"
	}
	return host
}

// listener serves the handler on one address and can move to another
// without a restart: it binds the new address first, then closes the old.
type listener struct {
	handler http.Handler

	mu   sync.Mutex
	srv  *http.Server
	addr string
}

func (l *listener) Serve(addr string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.srv != nil && addr == l.addr {
		return nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	srv := &http.Server{Handler: l.handler}
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("http server stopped", "addr", addr, "err", err)
		}
	}()
	if old := l.srv; old != nil {
		slog.Info("moved to a new listen address", "from", l.addr, "to", addr)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if old.Shutdown(ctx) != nil {
				old.Close()
			}
		}()
	}
	l.srv, l.addr = srv, addr
	return nil
}

// Close stops serving. Open streams get a few seconds to finish, then are
// cut: a player holding a range read would otherwise block forever.
func (l *listener) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if l.srv.Shutdown(ctx) != nil {
			l.srv.Close()
		}
	}
}

func slogWarn(what string, err error) { slog.Warn(what, "err", err) }

// providerLabel names a debrid account the way the UI does elsewhere.
func providerLabel(name string) string {
	switch name {
	case "torbox":
		return "TorBox"
	case "realdebrid":
		return "Real-Debrid"
	case "usenet":
		return "Usenet"
	}
	return name
}

// confirmServerToken waits for plex.tv to accept the server token. A real
// PMS sees 403 for a few seconds after claiming, then 200.
func confirmServerToken(ctx context.Context, tv *plextv.Client, token string) {
	var err error
	for range 20 {
		if err = tv.CheckServerToken(ctx, token); err == nil {
			slog.Info("plex.tv accepts the server token")
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
	slog.Warn("plex.tv still rejects the server token; Plex apps will say Not authorized", "err", err)
}

// renamed reports whether a scraper or indexer got another name.
func renamed(old, cur config.Config) bool {
	names := map[string]string{}
	for _, x := range old.ScraperList() {
		names["s"+x.ID] = x.Name
	}
	for _, x := range old.Indexers {
		names["i"+x.ID] = x.Name
	}
	for _, x := range cur.ScraperList() {
		if n, ok := names["s"+x.ID]; ok && n != x.Name {
			return true
		}
	}
	for _, x := range cur.Indexers {
		if n, ok := names["i"+x.ID]; ok && n != x.Name {
			return true
		}
	}
	return false
}
