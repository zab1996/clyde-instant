// Package webui is Clyde Instant's admin interface at /instant/: status, library,
// Versions, the resolve log and settings. Only the plex.tv account that
// owns the server can sign in (Plex PIN sign-in).
package webui

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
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
	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/resolve"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// AppVersion is shown under the name in the top bar (set by main).
var AppVersion = "0.1.0-dev"

// App is what the UI reads and changes.
type App interface {
	Status(ctx context.Context) Status
	Streams() []StreamStatus // what clients are playing now
	// Plays are the latest plays; Records the latest release picks, which
	// opening a title makes too.
	Plays(ctx context.Context) []PlayStatus
	Records() []resolve.Record
	Record(id int) (resolve.Record, bool)
	Versions() (versions map[string]rank.Version, active string)
	SaveVersion(name string, v rank.Version) error
	// RenameVersion saves v under a new name in place of the old one.
	RenameVersion(from, to string, v rank.Version) error
	DeleteVersion(name string) error
	SetActiveVersion(name string) error
	Library() *library.Library // nil without TMDB
	Resolve(ctx context.Context, m *catalog.Movie) error
	// Pin pins a release to a title (resolve.TitleKey); "" unpins.
	Pin(key, release string) error
	Keys() map[string]bool // which keys are set
	SetKey(name, value string) error
}

type Status struct {
	ServerName, MachineID, Owner string
	TokenOK                      bool
	Connections                  []string
	Providers                    []ProviderStatus
	ActiveVersion                string
	Resolves                     int
	CacheUsed, CacheMax          int64 // Usenet disk cache, bytes
	Budget                       []budget.Stat
}

// StreamStatus is one client playing a title now.
type StreamStatus struct {
	Title                     string
	Year                      int
	Product, Device, Platform string
	Address                   string
	Mode, State               string
	Release, Provider         string // empty for local files and before resolving
	Remote                    bool
	Video, Audio              string
	PositionMs, DurationMs    int64
	Bytes                     int64
	Rate                      float64 // bytes per second
	Started                   time.Time
}

// PlayStatus is one play, going on or over.
type PlayStatus struct {
	At                     time.Time
	Title                  string
	Year                   int
	User                   string
	Product, Device        string
	Release, Provider      string
	Remote                 bool
	PositionMs, DurationMs int64
	Watched                bool
}

type ProviderStatus struct {
	Name       string
	Configured bool
}

type Server struct {
	App App
	// Diagnostics are extra lines for a shared log (Usenet provider
	// counters...); nil adds none.
	Diagnostics func(ctx context.Context) []string
	// Authorize reports whether a plex.tv user token is the owner's.
	Authorize func(ctx context.Context, token string) (bool, error)
	// MachineID seeds the UI's own plex.tv client identifier.
	MachineID string
	// Config is the settings store the Settings page and setup wizard edit.
	Config *config.Store
	// Claimed reports whether the server has an owner. Until it does, the
	// first Plex account to sign in claims it through Claim.
	Claimed func() bool
	Claim   func(ctx context.Context, userToken string) error
	// SessionsPath keeps web sign-ins across restarts (hashes only).
	SessionsPath string
	// Viewers are the people who may use the server, the owner first.
	Viewers func(ctx context.Context) ([]Viewer, error)
	// Private are more values to hide in a shared log (the server token).
	Private func() []string
	// PasteSite is where logs are shared (tests; default paste.c-net.org).
	PasteSite string
	// Logs is the recent log, for the Logs page (nil: no page content).
	Logs *logbuf.Ring
	// CheckUpdates asks GitHub for newer releases (top bar notice).
	CheckUpdates bool
	// DataDir is the data folder, for backups.
	DataDir string
	// Restart stops the server so it starts again (Docker's restart
	// policy); nil when it cannot.
	Restart func()

	HTTP *http.Client

	once     sync.Once
	updates  updates
	tmpl     map[string]*template.Template
	mu       sync.Mutex
	sessions map[string]time.Time
}

func (s *Server) init() {
	s.once.Do(func() {
		s.sessions = map[string]time.Time{}
		s.loadSessions()
		if s.HTTP == nil {
			s.HTTP = &http.Client{Timeout: 15 * time.Second}
		}
		funcs := template.FuncMap{
			"gb":     func(f float64) string { return strconv.FormatFloat(f, 'f', 2, 64) },
			"score":  func(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) },
			"ago":    ago,
			"dur":    func(d time.Duration) string { return d.Round(100 * time.Millisecond).String() },
			"poster": poster,
			"tmdbImg": func(path string) string {
				if path == "" {
					return ""
				}
				return "https://image.tmdb.org/t/p/w185" + path
			},
			"tmdbURL":     func(id int) string { return fmt.Sprintf("https://www.themoviedb.org/movie/%d", id) },
			"inc":         func(i int) int { return i + 1 },
			"other":       otherScore,
			"bytes":       humanBytes,
			"hasPrefix":   strings.HasPrefix,
			"shortURL":    shortURL,
			"icon":        icon,
			"join":        strings.Join,
			"machineZone": machineZone,
			"dict": func(kv ...any) map[string]any {
				m := map[string]any{}
				for i := 0; i+1 < len(kv); i += 2 {
					k, _ := kv[i].(string)
					m[k] = kv[i+1]
				}
				return m
			},
			"add":   func(a, b int) int { return a + b },
			"clock": clock,
			"pct": func(pos, total any) int64 {
				p, t := toInt64(pos), toInt64(total)
				if t <= 0 {
					return 0
				}
				return min(100, p*100/t)
			},
			"markdown": markdown,
			"rate": func(perSecond float64) string {
				switch {
				case perSecond <= 0:
					return "no limit"
				case perSecond >= 1:
					return strconv.FormatFloat(perSecond, 'f', -1, 64) + " a second"
				default:
					return "1 every " + strconv.FormatFloat(1/perSecond, 'f', 0, 64) + " s"
				}
			},
		}
		s.tmpl = map[string]*template.Template{}
		pages, _ := fs.Glob(templateFS, "templates/*.html")
		for _, p := range pages {
			name := strings.TrimSuffix(strings.TrimPrefix(p, "templates/"), ".html")
			if name == "layout" || strings.HasPrefix(name, "_") {
				continue
			}
			// _*.html hold sections shared between pages (settings, setup).
			s.tmpl[name] = template.Must(template.New("layout.html").Funcs(funcs).ParseFS(templateFS,
				"templates/layout.html", "templates/_*.html", p))
		}
	})
}

// Handler serves the UI under /instant/.
func (s *Server) Handler() http.Handler {
	s.init()
	mux := http.NewServeMux()
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET "+prefix+"/static/", http.StripPrefix(prefix+"/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET "+prefix+"/login", s.loginPage)
	mux.HandleFunc("POST "+prefix+"/login", s.loginStart)
	mux.HandleFunc("GET "+prefix+"/login/done", s.loginDone)

	page := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.requireOwner(h)) }
	page("GET "+prefix+"/{$}", s.statusPage)
	page("GET "+prefix+"/library", s.libraryPage)
	page("GET "+prefix+"/show/{tmdb}", s.showPage)
	page("POST "+prefix+"/library", s.libraryAction)
	page("GET "+prefix+"/versions", s.versionsPage)
	page("POST "+prefix+"/versions", s.versionsAction)
	page("POST "+prefix+"/versions/import", s.versionsImport)
	page("GET "+prefix+"/versions/edit", s.versionEditPage)
	page("POST "+prefix+"/versions/edit", s.versionSave)
	page("GET "+prefix+"/users", s.usersPage)
	page("POST "+prefix+"/users/version", s.usersVersion)
	page("GET "+prefix+"/log", s.logPage)
	page("GET "+prefix+"/log/{id}", s.logDetailPage)
	page("POST "+prefix+"/log/{id}/pin", s.pinRelease)
	page("GET "+prefix+"/logs", s.logsPage)
	page("GET "+prefix+"/releases", s.releasesPage)
	page("GET "+prefix+"/logs/share", func(w http.ResponseWriter, r *http.Request) { s.logsDownload(w, r, false) })
	page("POST "+prefix+"/logs/share", s.logsShare)
	page("GET "+prefix+"/settings", s.settingsPage)
	page("GET "+prefix+"/backup", s.backupDownload)
	page("POST "+prefix+"/backup/restore", s.backupRestore)
	page("POST "+prefix+"/settings/{section}", s.settingsSave)
	page("POST "+prefix+"/test", s.testAction)
	page("GET "+prefix+"/setup", s.setupPage)
	page("POST "+prefix+"/setup/finish", s.setupFinish)
	page("POST "+prefix+"/logout", s.logout)
	mux.HandleFunc("GET "+prefix, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, prefix+"/", http.StatusFound)
	})
	return mux
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, data map[string]any) {
	t := s.tmpl[name]
	if t == nil {
		http.Error(w, "no template "+name, http.StatusInternalServerError)
		return
	}
	if data == nil {
		data = map[string]any{}
	}
	data["Page"] = name
	data["SignedIn"] = s.signedIn(r)
	data["Flash"] = r.URL.Query().Get("msg")
	data["AppVersion"] = AppVersion
	if data["SignedIn"] == true {
		if rel, ok := s.newer(); ok {
			data["Update"] = rel
		}
	}
	data["NeedZone"] = s.Config != nil && s.Config.Get().Server.TimeZone == "" && needsZone() && data["SignedIn"] == true
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := t.Execute(w, data); err != nil && r.Context().Err() == nil && !errors.Is(err, syscall.EPIPE) {
		slog.Warn("render", "page", name, "err", err) // a closed page is not a problem
	}
}

func back(w http.ResponseWriter, r *http.Request, to, msg string) {
	if msg != "" {
		to += map[bool]string{true: "&", false: "?"}[strings.Contains(to, "?")] + "msg=" + url.QueryEscape(msg)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (s *Server) statusPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("partial") == "streams" {
		// The page polls this to keep "Now streaming" live.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err := s.tmpl["status"].ExecuteTemplate(w, "streams", s.App.Streams()); err != nil {
			slog.Warn("render streams", "err", err)
		}
		return
	}
	s.render(w, r, "status", map[string]any{"S": s.App.Status(r.Context()), "Streams": s.App.Streams(),
		"Recent": firstN(s.App.Plays(r.Context()), 5)})
}

// machineZone names this machine's time zone for people: TZ, else the zone's
// abbreviation and offset.
func machineZone() string {
	if tz := os.Getenv("TZ"); tz != "" {
		return tz
	}
	if name := time.Local.String(); name != "Local" {
		return name
	}
	return time.Now().Format("MST, UTC-07:00")
}
