// Package config is Clyde Instant's settings store: one owner-only JSON file in
// the data folder, edited from the web UI and the setup wizard. Parts of
// Clyde Instant subscribe to changes and apply them without a restart.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // every zone, also where the system has none

	"github.com/zab1996/clyde-instant/internal/fsutil"
)

type Config struct {
	Server   Server            `json:"server"`
	Storage  Storage           `json:"storage"`
	Playback Playback          `json:"playback"`
	Keys     map[string]string `json:"keys"` // tmdb, torbox, realdebrid
	Usenet   []UsenetProvider  `json:"usenet_providers"`
	// UsenetMode is how articles are spread over the main providers:
	// "" balanced (speed-aware: faster providers get more requests) or
	// "priority" (the lowest priority number with a free connection first,
	// overflow to the next).
	UsenetMode string    `json:"usenet_mode,omitempty"`
	Subs       Subtitles `json:"opensubtitles"`
	Indexers   []Indexer `json:"indexers"`
	// Scrapers find torrents for the debrid accounts. nil means the
	// defaults (Torrentio and Nyaa); see ScraperList.
	Scrapers []Scraper `json:"scrapers"`
	// Rows are the Plex libraries' rows (Settings > Library rows).
	Rows LibraryRows `json:"library_rows,omitempty"`
	// PosterURL is where movie and show posters come from when set: a poster
	// service's address (btttr.cc, RPDB) with {imdb_id}, or {type} and
	// {tmdb_id}, in it. Empty: TMDB's own posters.
	PosterURL string `json:"poster_url,omitempty"`
	// UserVersions is the Version of each viewer with one of their own, by
	// plex.tv account id; the others have the active one.
	UserVersions map[string]string `json:"user_versions,omitempty"`
	// AwayVersions is the Version used away from home (a request not from a
	// private address), by plex.tv account id; "*" is everyone's. Without one
	// the Version at home is used.
	AwayVersions map[string]string `json:"away_versions,omitempty"`
	// SetupDone is set when the setup wizard finishes. Until then the web
	// UI sends the owner to the wizard.
	SetupDone bool `json:"setup_done"`
}

type Server struct {
	Name string `json:"name"`
	// MoviesName and TVName are the libraries' names in Plex apps; empty:
	// "Movies" and "TV Shows".
	MoviesName string   `json:"movies_name,omitempty"`
	TVName     string   `json:"tv_name,omitempty"`
	Listen     string   `json:"listen"`  // host:port for the PMS protocol and web UI
	Publish    []string `json:"publish"` // URLs given to plex.tv for clients
	// RemotePort is the port forwarded on the router to Listen's port, for
	// remote access as Plex does it: the public address plex.tv sees is
	// published with it, and secure plex.direct connections are served.
	// 0: off.
	RemotePort int `json:"remote_port,omitempty"`
	// PlexProduct is the product name registered with plex.tv. Plex apps
	// only list servers whose product is "Plex Media Server".
	PlexProduct string `json:"plex_product"`
	// TimeZone is where "today" is (an IANA name such as America/Toronto);
	// empty: this machine's.
	TimeZone string `json:"time_zone,omitempty"`
}

// CheckPosterURL says what is wrong with a poster address, if anything.
func CheckPosterURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("poster address: a full address starting with https://")
	}
	if !strings.Contains(raw, "{imdb_id}") && !strings.Contains(raw, "{tmdb_id}") {
		return errors.New("poster address: it needs {imdb_id} or {tmdb_id} where the title goes")
	}
	return nil
}

// Zone is the time zone in use.
func (c Config) Zone() *time.Location {
	if c.Server.TimeZone != "" {
		if z, err := time.LoadLocation(c.Server.TimeZone); err == nil {
			return z
		}
	}
	return time.Local
}

type Storage struct {
	// CacheDir holds fetched media (Usenet segments) for repeat reads.
	CacheDir   string `json:"cache_dir"`
	CacheMaxGB int    `json:"cache_max_gb"`
	// SegmentsDir holds the short-lived pieces a remux writes for clients
	// that cannot direct play (browsers).
	SegmentsDir string `json:"segments_dir"`
}

type Playback struct {
	// DirectPlayOnly stops Clyde Instant offering any conversion, even a copy
	// remux: apps that can direct play always do, the rest show Plex's
	// "cannot convert" message.
	DirectPlayOnly bool `json:"direct_play_only"`
	// ConvertBrowserAudio lets a browser have the sound converted to AAC when
	// it cannot decode it (Dolby, DTS), also with direct play only. The video
	// is always copied, and Plex apps never get a conversion by this.
	ConvertBrowserAudio bool `json:"convert_browser_audio,omitempty"`
	// VideoEncoder converts video when Direct play only is off: "" or "cpu",
	// "nvidia" (NVENC), "vaapi" (Intel/AMD).
	VideoEncoder string `json:"video_encoder,omitempty"`
}

// Subtitles is how subtitles are found: the providers (keys and logins) and
// what to download when a title plays. The JSON name stays "opensubtitles"
// for configs written before other providers existed.
type Subtitles struct {
	// OpenSubtitles turns OpenSubtitles on. Username and Password are the
	// login; it is used on opensubtitles.org, which needs no API key.
	OpenSubtitles bool   `json:"opensubtitles_on"`
	Username      string `json:"username"`
	Password      string `json:"password"`
	// OrgUsername and OrgPassword are an opensubtitles.org login, for when it
	// differs from the one above; empty uses the one above.
	OrgUsername string `json:"org_username,omitempty"`
	OrgPassword string `json:"org_password,omitempty"`
	// APIKey is an OpenSubtitles.com API key: not needed. Kept for configs that
	// have one; with it, OpenSubtitles.com's own API is asked as well.
	APIKey string `json:"api_key,omitempty"`
	// SubDL and SubSource API keys (free from their account pages).
	SubDLKey     string `json:"subdl_key,omitempty"`
	SubSourceKey string `json:"subsource_key,omitempty"`
	// Gestdown (Addic7ed mirror, TV only) needs no account; on by default.
	Gestdown bool `json:"gestdown"`
	// TVsubtitles (tvsubtitles.net): TV only, no account.
	TVsubtitles bool `json:"tvsubtitles"`

	Languages []string `json:"languages"` // ISO 639-1, e.g. en, fr
	// Auto downloads subtitles when a title starts playing.
	Auto bool `json:"auto"`
	// AddWhenEmbedded also adds a language the release already carries.
	AddWhenEmbedded bool `json:"add_when_embedded,omitempty"`
	// HearingImpaired is "" (either), "prefer" or "avoid" (SDH/CC).
	HearingImpaired string `json:"hearing_impaired,omitempty"`
	// Select is when a downloaded subtitle is turned on: "" only when the
	// audio is in another language, "always", or "never" (just listed).
	Select string `json:"select,omitempty"`
}

// OpenSubtitlesKey is an OpenSubtitles.com key saved by an older version, ""
// without one.
func (s Subtitles) OpenSubtitlesKey() string { return s.APIKey }

// OrgLogin is the login for opensubtitles.org.
func (s Subtitles) OrgLogin() (user, pass string) {
	if s.OrgUsername != "" {
		return s.OrgUsername, s.OrgPassword
	}
	return s.Username, s.Password
}

// AnyProvider reports whether some subtitle provider can be asked.
func (s Subtitles) AnyProvider() bool {
	user, _ := s.OrgLogin()
	return s.OpenSubtitles && user != "" || s.OpenSubtitlesKey() != "" || s.SubDLKey != "" || s.SubSourceKey != "" || s.Gestdown || s.TVsubtitles
}

// Scraper is one torrent scraper. Name is its instance name, as Clyde
// names them (Zilean_1), which Version scraper priorities refer to.
type Scraper struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"` // torrentio, stremio, zilean, jackett, nyaa
	URL     string `json:"url"`  // stremio: the add-on's manifest URL
	APIKey  string `json:"api_key,omitempty"`
	Enabled bool   `json:"enabled"`
}

// ScraperTypes are the kinds of scraper, with a label for the UI.
var ScraperTypes = []struct{ Type, Label, Help string }{
	{"torrentio", "Torrentio", "Public Stremio add-on. URL optional: paste your Torrentio manifest URL to use your own options."},
	{"stremio", "Stremio add-on", "Any Stremio stream add-on: Comet, MediaFusion, AIOStreams, ... Paste its manifest URL."},
	{"zilean", "Zilean", "Your Zilean instance (DMM hash lists), e.g. http://192.168.1.10:8181."},
	{"jackett", "Jackett", "Your Jackett instance and its API key; every indexer in it is searched."},
	{"nyaa", "Nyaa", "nyaa.si, used for anime only."},
}

// DefaultScrapers are what a fresh install searches.
func DefaultScrapers() []Scraper {
	return []Scraper{{ID: "torrentio", Name: "Torrentio_1", Type: "torrentio", Enabled: true},
		{ID: "nyaa", Name: "Nyaa_1", Type: "nyaa", Enabled: true}}
}

// ScraperList is the scrapers in use: the defaults until any is saved.
func (c Config) ScraperList() []Scraper {
	if c.Scrapers == nil {
		return DefaultScrapers()
	}
	return c.Scrapers
}

type UsenetProvider struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	TLS         bool   `json:"tls"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	Connections int    `json:"connections"`
	// Priority orders main providers (lower first; equal ones share load).
	Priority int `json:"priority"`
	// Backfill providers (block accounts) are asked only for articles
	// every main provider is missing.
	Backfill bool `json:"backfill"`
	Enabled  bool `json:"enabled"`
}

type Indexer struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url"` // Newznab base URL, without /api
	APIKey  string `json:"api_key"`
	Enabled bool   `json:"enabled"`
	// DailyLimit is the indexer's API hits per day (0: none set). Clyde
	// Instant stops searching it for the day once reached.
	DailyLimit int `json:"daily_limit,omitempty"`
}

// Defaults is a fresh install's configuration, with folders inside the
// data folder.
func Defaults(dataDir string) Config {
	if abs, err := filepath.Abs(dataDir); err == nil {
		dataDir = abs
	}
	return Config{
		Server: Server{Name: "Clyde Instant", Listen: "0.0.0.0:32450", PlexProduct: "Plex Media Server"},
		Storage: Storage{CacheDir: filepath.Join(dataDir, "cache"), CacheMaxGB: 32,
			SegmentsDir: filepath.Join(dataDir, "transcode")},
		Keys: map[string]string{},
		// The subtitle providers that need no account.
		Subs: Subtitles{OpenSubtitles: true, Gestdown: true, TVsubtitles: true},
	}
}

// Validate checks values a running server would trip over.
func (c Config) Validate() error {
	if strings.TrimSpace(c.Server.Name) == "" {
		return errors.New("server name is empty")
	}
	if _, port, err := net.SplitHostPort(c.Server.Listen); err != nil || port == "" {
		return fmt.Errorf("listen address %q is not host:port", c.Server.Listen)
	}
	if z := c.Server.TimeZone; z != "" {
		if _, err := time.LoadLocation(z); err != nil {
			return fmt.Errorf("time zone %q is not known (use a name such as America/Toronto)", z)
		}
	}
	for _, u := range c.Server.Publish {
		p, err := url.Parse(u)
		if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
			return fmt.Errorf("published address %q is not an http(s) URL", u)
		}
	}
	if c.Storage.CacheDir == "" || c.Storage.SegmentsDir == "" {
		return errors.New("cache and segments folders must be set")
	}
	if c.Storage.CacheMaxGB < 0 {
		return errors.New("cache size cannot be negative")
	}
	for _, p := range c.Usenet {
		if p.Host == "" || p.Port <= 0 || p.Port > 65535 {
			return fmt.Errorf("usenet provider %q needs a host and port", p.Name)
		}
		if p.Connections <= 0 {
			return fmt.Errorf("usenet provider %q needs at least one connection", p.Name)
		}
	}
	for _, ix := range c.Indexers {
		if p, err := url.Parse(ix.URL); err != nil || p.Host == "" {
			return fmt.Errorf("indexer %q has no valid URL", ix.Name)
		}
	}
	return nil
}

// clone deep-copies c so callers cannot change the store's copy.
func (c Config) clone() Config {
	out := c
	out.Server.Publish = append([]string(nil), c.Server.Publish...)
	out.Keys = make(map[string]string, len(c.Keys))
	for k, v := range c.Keys {
		out.Keys[k] = v
	}
	out.Usenet = append([]UsenetProvider(nil), c.Usenet...)
	out.Indexers = append([]Indexer(nil), c.Indexers...)
	if c.Scrapers != nil { // empty (all removed) stays distinct from nil (defaults)
		out.Scrapers = append(make([]Scraper, 0, len(c.Scrapers)), c.Scrapers...)
	}
	out.Rows = c.Rows.clone()
	out.UserVersions = maps.Clone(c.UserVersions)
	out.AwayVersions = maps.Clone(c.AwayVersions)
	out.Subs.Languages = append([]string(nil), c.Subs.Languages...)
	return out
}

// NewID returns a short random id for a provider or indexer.
func NewID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Store holds the current configuration and saves every change.
type Store struct {
	path string

	mu   sync.Mutex
	cfg  Config
	subs []Subscriber
}

// Subscriber is told about each saved change.
type Subscriber func(old, cur Config)

// Open loads path. When it does not exist, seed builds the first
// configuration (defaults plus anything carried over from older files)
// and it is saved.
func Open(path string, seed func() Config) (*Store, error) {
	s := &Store{path: path}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		s.cfg = seed()
		s.cfg.Rows.keepHome()
		if s.cfg.Keys == nil {
			s.cfg.Keys = map[string]string{}
		}
		if err := s.save(); err != nil {
			return nil, err
		}
		return s, nil
	case err != nil:
		return nil, err
	}
	s.cfg = Defaults(filepath.Dir(path))
	if err := json.Unmarshal(b, &s.cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	s.cfg.Rows.keepHome()
	if s.cfg.Keys == nil {
		s.cfg.Keys = map[string]string{}
	}
	// Older files kept folders relative to the working directory.
	for _, dir := range []*string{&s.cfg.Storage.CacheDir, &s.cfg.Storage.SegmentsDir} {
		if *dir != "" && !filepath.IsAbs(*dir) {
			if abs, err := filepath.Abs(*dir); err == nil {
				*dir = abs
			}
		}
	}
	return s, nil
}

// Get returns a copy of the current configuration.
func (s *Store) Get() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.clone()
}

// Update applies fn to a copy, validates and saves it, then tells
// subscribers. Nothing changes if fn or validation fails.
func (s *Store) Update(fn func(c *Config) error) error {
	s.mu.Lock()
	old := s.cfg.clone()
	next := s.cfg.clone()
	if err := fn(&next); err != nil {
		s.mu.Unlock()
		return err
	}
	if err := next.Validate(); err != nil {
		s.mu.Unlock()
		return err
	}
	s.cfg = next
	if err := s.save(); err != nil {
		s.cfg = old
		s.mu.Unlock()
		return err
	}
	subs := append([]Subscriber(nil), s.subs...)
	cur := s.cfg.clone()
	s.mu.Unlock()
	for _, fn := range subs {
		fn(old, cur)
	}
	return nil
}

// OnChange registers fn to run after every saved change.
func (s *Store) OnChange(fn Subscriber) {
	s.mu.Lock()
	s.subs = append(s.subs, fn)
	s.mu.Unlock()
}

// save writes the file atomically, owner-only (it holds keys and passwords).
func (s *Store) save() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	return fsutil.WriteJSON(s.path, s.cfg)
}
