// Package webui is Clyde Instant's admin interface at /instant/: status, library,
// Versions, the resolve log and settings. Only the plex.tv account that
// owns the server can sign in (Plex PIN sign-in).
package webui

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/zab1996/clyde-instant/internal/budget"
	"html/template"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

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

// The UI's plex.tv identity. The PIN request, the poll and the auth page's
// context must all name the same product, or app.plex.tv refuses the PIN
// ("We were unable to complete this request").
const (
	webProduct = "Clyde Instant Web"
	webVersion = "0.1"
)

const (
	prefix        = "/instant"
	sessionCookie = "clydeinstant_session"
	pinCookie     = "clydeinstant_pin"
	sessionTTL    = 30 * 24 * time.Hour
)

// AppVersion is shown under the name in the top bar (set by main).
var AppVersion = "0.1.0-dev"

// App is what the UI reads and changes.
type App interface {
	Status(ctx context.Context) Status
	Streams() []StreamStatus // what clients are playing now
	Records() []resolve.Record
	Record(id int) (resolve.Record, bool)
	Versions() (versions map[string]rank.Version, active string)
	SaveVersion(name string, v rank.Version) error
	DeleteVersion(name string) error
	SetActiveVersion(name string) error
	Library() *library.Library // nil without TMDB
	Resolve(ctx context.Context, m *catalog.Movie) error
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

type ProviderStatus struct {
	Name       string
	Configured bool
}

type Server struct {
	App App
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

	HTTP *http.Client

	once     sync.Once
	tmpl     map[string]*template.Template
	mu       sync.Mutex
	sessions map[string]time.Time
}

// clientID is the UI's plex.tv identity for PIN sign-in. It must not be the
// server's machine id: a PIN's token belongs to the device that asked.
func (s *Server) clientID() string {
	sum := sha1.Sum([]byte(s.MachineID + "/webui"))
	return hex.EncodeToString(sum[:])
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
			"tmdbURL":   func(id int) string { return fmt.Sprintf("https://www.themoviedb.org/movie/%d", id) },
			"inc":       func(i int) int { return i + 1 },
			"other":     otherScore,
			"bytes":     humanBytes,
			"hasPrefix": strings.HasPrefix,
			"shortURL":  shortURL,
			"icon":      icon,
			"join":      strings.Join,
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

// humanBytes formats a byte count (int64 or float64) with binary units:
// 1.4 GB, 820 MB.
func humanBytes(v any) string {
	var n float64
	switch x := v.(type) {
	case int64:
		n = float64(x)
	case float64:
		n = x
	}
	units := []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for n >= 1024 && i < len(units)-1 {
		n /= 1024
		i++
	}
	if i == 0 {
		return strconv.FormatFloat(n, 'f', 0, 64) + " B"
	}
	return strconv.FormatFloat(n, 'f', 1, 64) + " " + units[i]
}

// clock formats milliseconds as h:mm:ss (or m:ss under an hour).
func clock(ms int64) string {
	t := ms / 1000
	if t >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", t/3600, t/60%60, t%60)
	}
	return fmt.Sprintf("%d:%02d", t/60, t%60)
}

func poster(m *catalog.Movie) string {
	if m == nil || m.PosterPath == "" {
		return ""
	}
	return "https://image.tmdb.org/t/p/w185" + m.PosterPath
}

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return t.Format("Jan 2 15:04")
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
	page("GET "+prefix+"/log", s.logPage)
	page("GET "+prefix+"/log/{id}", s.logDetailPage)
	page("GET "+prefix+"/logs", s.logsPage)
	page("GET "+prefix+"/logs/share", func(w http.ResponseWriter, r *http.Request) { s.logsDownload(w, r, false) })
	page("POST "+prefix+"/logs/share", s.logsShare)
	page("GET "+prefix+"/settings", s.settingsPage)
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

// --- sessions -----------------------------------------------------------

func randomID() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// sessionKey is what is stored for a session: a hash, so the sessions
// file cannot be used to sign in.
func sessionKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

// loadSessions restores sign-ins from SessionsPath, so a restart does not
// sign the owner out.
func (s *Server) loadSessions() {
	if s.SessionsPath == "" {
		return
	}
	raw, err := os.ReadFile(s.SessionsPath)
	if err != nil {
		return
	}
	var saved map[string]time.Time
	if json.Unmarshal(raw, &saved) != nil {
		return
	}
	now := time.Now()
	for k, exp := range saved {
		if exp.After(now) {
			s.sessions[k] = exp
		}
	}
}

// saveSessionsLocked writes the live sessions (s.mu held).
func (s *Server) saveSessionsLocked() {
	if s.SessionsPath == "" {
		return
	}
	now := time.Now()
	for k, exp := range s.sessions {
		if !exp.After(now) {
			delete(s.sessions, k)
		}
	}
	raw, _ := json.Marshal(s.sessions)
	tmp := s.SessionsPath + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, s.SessionsPath)
	}
}

func (s *Server) newSession(w http.ResponseWriter) {
	id := randomID()
	s.mu.Lock()
	s.sessions[sessionKey(id)] = time.Now().Add(sessionTTL)
	s.saveSessionsLocked()
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: id, Path: prefix, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, MaxAge: int(sessionTTL.Seconds())})
}

func (s *Server) signedIn(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := sessionKey(c.Value)
	exp, ok := s.sessions[key]
	if ok && time.Now().After(exp) {
		delete(s.sessions, key)
		return false
	}
	return ok
}

// sameOrigin blocks cross-site form posts.
func sameOrigin(r *http.Request) bool {
	src := r.Header.Get("Origin")
	if src == "" {
		src = r.Header.Get("Referer")
	}
	if src == "" {
		return false
	}
	u, err := url.Parse(src)
	return err == nil && u.Host == r.Host
}

func (s *Server) requireOwner(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.signedIn(r) {
			http.Redirect(w, r, prefix+"/login", http.StatusFound)
			return
		}
		if r.Method == http.MethodPost && !sameOrigin(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if s.Config != nil && !s.Config.Get().SetupDone && r.Method == http.MethodGet &&
			!strings.HasPrefix(r.URL.Path, prefix+"/setup") {
			http.Redirect(w, r, prefix+"/setup", http.StatusFound)
			return
		}
		h(w, r)
	})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.mu.Lock()
		delete(s.sessions, sessionKey(c.Value))
		s.saveSessionsLocked()
		s.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: prefix, MaxAge: -1})
	http.Redirect(w, r, prefix+"/login", http.StatusFound)
}

// --- Plex PIN sign-in ---------------------------------------------------

func (s *Server) plexTV(ctx context.Context, method, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, method, "https://plex.tv"+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Client-Identifier", s.clientID())
	req.Header.Set("X-Plex-Product", webProduct)
	req.Header.Set("X-Plex-Version", webVersion)
	req.Header.Set("X-Plex-Platform", "Web")
	req.Header.Set("X-Plex-Device-Name", webProduct)
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("plex.tv %s: HTTP %d", path, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if s.signedIn(r) {
		http.Redirect(w, r, prefix+"/", http.StatusFound)
		return
	}
	s.render(w, r, "login", map[string]any{"Error": r.URL.Query().Get("error"),
		"Unclaimed": s.Claimed != nil && !s.Claimed()})
}

func (s *Server) loginStart(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	var pin struct {
		ID   int    `json:"id"`
		Code string `json:"code"`
	}
	if err := s.plexTV(r.Context(), http.MethodPost, "/api/v2/pins?strong=true", &pin); err != nil {
		slog.Warn("plex pin", "err", err)
		http.Redirect(w, r, prefix+"/login?error=plex.tv+unreachable", http.StatusFound)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: pinCookie, Value: strconv.Itoa(pin.ID) + ":" + pin.Code, Path: prefix + "/login",
		HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 600})
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	forward := scheme + "://" + r.Host + prefix + "/login/done"
	q := url.Values{"clientID": {s.clientID()}, "code": {pin.Code}, "forwardUrl": {forward},
		"context[device][product]": {webProduct}, "context[device][version]": {webVersion},
		"context[device][platform]": {"Web"}, "context[device][deviceName]": {webProduct}}
	http.Redirect(w, r, "https://app.plex.tv/auth#?"+q.Encode(), http.StatusFound)
}

func (s *Server) loginDone(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(pinCookie)
	if err != nil {
		http.Redirect(w, r, prefix+"/login?error=sign-in+expired", http.StatusFound)
		return
	}
	id, code, _ := strings.Cut(c.Value, ":")
	var pin struct {
		AuthToken string `json:"authToken"`
	}
	// The poll must carry the PIN's code, from the same client id.
	if err := s.plexTV(r.Context(), http.MethodGet, "/api/v2/pins/"+url.PathEscape(id)+"?code="+url.QueryEscape(code), &pin); err != nil || pin.AuthToken == "" {
		http.Redirect(w, r, prefix+"/login?error=sign-in+not+finished", http.StatusFound)
		return
	}
	if s.Claimed != nil && !s.Claimed() {
		if err := s.Claim(r.Context(), pin.AuthToken); err != nil {
			slog.Warn("claiming the server failed", "err", err)
			http.Redirect(w, r, prefix+"/login?error="+url.QueryEscape("claiming the server failed: "+err.Error()), http.StatusFound)
			return
		}
	}
	ok, err := s.Authorize(r.Context(), pin.AuthToken)
	if err != nil || !ok {
		http.Redirect(w, r, prefix+"/login?error=that+account+does+not+own+this+server", http.StatusFound)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: pinCookie, Value: "", Path: prefix + "/login", MaxAge: -1})
	s.newSession(w)
	http.Redirect(w, r, prefix+"/", http.StatusFound)
}

// --- rendering ----------------------------------------------------------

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

// --- pages --------------------------------------------------------------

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
		"Recent": firstN(s.App.Records(), 5)})
}

func firstN(rs []resolve.Record, n int) []resolve.Record {
	if len(rs) > n {
		return rs[:n]
	}
	return rs
}

type movieCard struct {
	Movie          *catalog.Movie
	Pinned, Hidden bool
}

func (s *Server) libraryPage(w http.ResponseWriter, r *http.Request) {
	lib := s.App.Library()
	data := map[string]any{"Query": r.URL.Query().Get("q"), "HasLibrary": lib != nil}
	if lib != nil {
		ctx := r.Context()
		cards := func(ms []*catalog.Movie) []movieCard {
			var out []movieCard
			for _, m := range ms {
				out = append(out, movieCard{m, lib.IsPinned(m.TMDBID), lib.IsHidden(m.TMDBID)})
			}
			return out
		}
		if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
			data["Results"] = cards(lib.Search(ctx, q))
		}
		pinned, hidden := lib.State()
		data["Sources"] = lib.SourceNames()
		if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
			data["ShowResults"] = lib.SearchShows(ctx, q)
		}
		if data["Query"] == "" {
			// Every row at once; each is cached afterwards.
			var mu sync.Mutex
			var wg sync.WaitGroup
			put := func(key string, f func() any) {
				wg.Add(1)
				go func() {
					defer wg.Done()
					v := f()
					mu.Lock()
					data[key] = v
					mu.Unlock()
				}()
			}
			put("Pinned", func() any { return cards(lib.Movies(ctx, pinned)) })
			put("MyList", func() any { return cards(lib.Row(ctx, "mylist")) })
			put("Hidden", func() any { return cards(lib.Movies(ctx, hidden)) })
			put("TrendingMovies", func() any { return cards(firstMovies(lib.Row(ctx, "trending"), 20)) })
			put("PopularMovies", func() any { return cards(firstMovies(lib.Row(ctx, "popular"), 20)) })
			put("TrendingShows", func() any { return firstShows(lib.ShowRow(ctx, "trending"), 20) })
			put("PopularShows", func() any { return firstShows(lib.ShowRow(ctx, "popular"), 20) })
			wg.Wait()
		}
	}
	s.render(w, r, "library", data)
}

func firstMovies(m []*catalog.Movie, n int) []*catalog.Movie {
	if len(m) > n {
		return m[:n]
	}
	return m
}

func firstShows(s []*catalog.Show, n int) []*catalog.Show {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// showPage lists a show's seasons and one season's episodes, each with
// Resolve (pick a release now and show why).
func (s *Server) showPage(w http.ResponseWriter, r *http.Request) {
	lib := s.App.Library()
	id, _ := strconv.Atoi(r.PathValue("tmdb"))
	if lib == nil || id == 0 {
		http.NotFound(w, r)
		return
	}
	sh := lib.Show(r.Context(), id)
	if sh == nil {
		back(w, r, prefix+"/library", "TMDB has no such show")
		return
	}
	season := 0
	if n, err := strconv.Atoi(r.URL.Query().Get("season")); err == nil {
		season = n
	}
	if sh.Season(season) == nil && len(sh.Seasons) > 0 {
		season = sh.Seasons[0].Number
	}
	var eps []*catalog.Movie
	if season > 0 {
		eps = lib.Episodes(r.Context(), sh, season)
	}
	s.render(w, r, "show", map[string]any{"Show": sh, "Season": season, "Episodes": eps})
}

func (s *Server) libraryAction(w http.ResponseWriter, r *http.Request) {
	lib := s.App.Library()
	id, _ := strconv.Atoi(r.FormValue("tmdb"))
	ret := r.FormValue("return")
	if !strings.HasPrefix(ret, prefix+"/") {
		ret = prefix + "/library"
	}
	if lib == nil || id == 0 {
		back(w, r, ret, "Nothing to change")
		return
	}
	// The library page toggles pins and hides in place and wants JSON back.
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		switch r.FormValue("action") {
		case "pin", "unpin":
			lib.Pin(id, r.FormValue("action") == "pin")
		case "hide", "unhide":
			lib.Hide(id, r.FormValue("action") == "hide")
		default:
			http.Error(w, "unknown action", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"pinned":%t,"hidden":%t}`, lib.IsPinned(id), lib.IsHidden(id))
		return
	}
	switch r.FormValue("action") {
	case "pin":
		lib.Pin(id, true)
		back(w, r, ret, "Added to the library")
	case "unpin":
		lib.Pin(id, false)
		back(w, r, ret, "Removed from the library")
	case "hide":
		lib.Hide(id, true)
		back(w, r, ret, "Hidden from rows and search")
	case "unhide":
		lib.Hide(id, false)
		back(w, r, ret, "Shown again")
	case "resolve", "resolve_episode":
		m := lib.Get(r.Context(), library.RemoteBase+id)
		name := ""
		if r.FormValue("action") == "resolve_episode" {
			m = lib.Get(r.Context(), id) // id is the episode's ratingKey
		}
		if m == nil {
			back(w, r, ret, "TMDB has no such title")
			return
		}
		name = m.Title
		if m.IsEpisode() {
			name = fmt.Sprintf("%s S%02dE%02d", m.Show.Title, m.Season, m.Number)
		}
		err := s.App.Resolve(r.Context(), m)
		if recs := s.App.Records(); len(recs) > 0 && recs[0].Movie == name {
			http.Redirect(w, r, fmt.Sprintf("%s/log/%d", prefix, recs[0].ID), http.StatusSeeOther)
			return
		}
		msg := "Resolved"
		if err != nil {
			msg = "Resolve failed: " + err.Error()
		}
		back(w, r, ret, msg)
	default:
		back(w, r, ret, "Unknown action")
	}
}

type versionRow struct {
	Name, Summary string
	Active        bool
	Chips         []chip
}

// chip is one rule of a Version shown on its card; Kind colours it
// ("k" key rule, "in"/"out" filters).
type chip struct{ Text, Kind string }

func versionChips(v rank.Version) []chip {
	res := v.String("max_resolution", "2160p")
	rule := map[string]string{"<=": "up to ", "==": "", ">=": "at least "}[v.String("resolution_wanted", "<=")]
	out := []chip{{rule + res, "k"}}
	if v.Bool("enable_hdr", false) {
		out = append(out, chip{"HDR", "k"})
	} else {
		out = append(out, chip{"no HDR", ""})
	}
	minS, maxS := v.Float("min_size_gb", 0.01), v.FloatOrInf("max_size_gb")
	if math.IsInf(maxS, 1) {
		if minS > 0.01 {
			out = append(out, chip{fmt.Sprintf("≥ %g GB", minS), ""})
		}
	} else {
		out = append(out, chip{fmt.Sprintf("%g–%g GB", minS, maxS), ""})
	}
	if maxB := v.FloatOrInf("max_bitrate_mbps"); !math.IsInf(maxB, 1) {
		out = append(out, chip{fmt.Sprintf("≤ %g Mbps", maxB), ""})
	}
	if l := v.String("language_code", ""); l != "" {
		out = append(out, chip{"audio " + l, ""})
	}
	if n := len(v.FilterPatterns("filter_in")); n > 0 {
		out = append(out, chip{fmt.Sprintf("must match %d", n), "in"})
	}
	if n := len(v.FilterPatterns("filter_out")); n > 0 {
		out = append(out, chip{fmt.Sprintf("%d filtered out", n), "out"})
	}
	if n := len(v.WeightedPatterns("preferred_filter_in")); n > 0 {
		out = append(out, chip{fmt.Sprintf("%d preferred", n), "in"})
	}
	if n := len(v.WeightedPatterns("preferred_filter_out")); n > 0 {
		out = append(out, chip{fmt.Sprintf("%d penalised", n), "out"})
	}
	if v.Bool("enable_scraper_priorities", false) {
		out = append(out, chip{"scraper priorities", ""})
	}
	if fb := resolve.FallbackOf(v); fb != "" {
		out = append(out, chip{"falls back to " + fb, ""})
	}
	return out
}

func (s *Server) versionRows() []versionRow {
	versions, active := s.App.Versions()
	var names []string
	for n := range versions {
		names = append(names, n)
	}
	sort.Strings(names)
	var rows []versionRow
	for _, n := range names {
		rows = append(rows, versionRow{n, summary(versions[n]), n == active, versionChips(versions[n])})
	}
	return rows
}

func (s *Server) versionsPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "versions", map[string]any{"Rows": s.versionRows(), "Return": prefix + "/versions"})
}

// versionsReturn is where a Versions action goes back to: the Versions page
// or the setup wizard's Versions step.
func versionsReturn(r *http.Request) string {
	if ret := r.FormValue("return"); strings.HasPrefix(ret, prefix+"/setup") {
		return ret
	}
	return prefix + "/versions"
}

func summary(v rank.Version) string {
	parts := []string{v.String("resolution_wanted", "<=") + " " + v.String("max_resolution", "2160p")}
	if v.Bool("enable_hdr", false) {
		parts = append(parts, "HDR")
	}
	minS, maxS := v.Float("min_size_gb", 0.01), v.FloatOrInf("max_size_gb")
	if math.IsInf(maxS, 1) {
		parts = append(parts, fmt.Sprintf("≥ %g GB", minS))
	} else {
		parts = append(parts, fmt.Sprintf("%g–%g GB", minS, maxS))
	}
	if n := len(v.FilterPatterns("filter_out")); n > 0 {
		parts = append(parts, fmt.Sprintf("%d filter-out", n))
	}
	if l := v.String("language_code", ""); l != "" {
		parts = append(parts, l)
	}
	return strings.Join(parts, " · ")
}

func (s *Server) versionsAction(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")
	versions, _ := s.App.Versions()
	switch r.FormValue("action") {
	case "activate":
		if err := s.App.SetActiveVersion(name); err != nil {
			back(w, r, versionsReturn(r), err.Error())
			return
		}
		back(w, r, versionsReturn(r), "Now playing with "+name)
	case "delete":
		if err := s.App.DeleteVersion(name); err != nil {
			back(w, r, versionsReturn(r), err.Error())
			return
		}
		back(w, r, versionsReturn(r), "Deleted "+name)
	case "duplicate":
		v, ok := versions[name]
		if !ok {
			back(w, r, versionsReturn(r), "No such Version")
			return
		}
		copyName := name + " copy"
		for i := 2; versions[copyName] != nil; i++ {
			copyName = fmt.Sprintf("%s copy %d", name, i)
		}
		c := rank.Version{}
		for k, x := range v {
			c[k] = x
		}
		if err := s.App.SaveVersion(copyName, c); err != nil {
			back(w, r, versionsReturn(r), err.Error())
			return
		}
		http.Redirect(w, r, prefix+"/versions/edit?name="+url.QueryEscape(copyName), http.StatusSeeOther)
	default:
		back(w, r, versionsReturn(r), "Unknown action")
	}
}

type formField struct {
	field
	Value   string
	Checked bool
}

func (s *Server) versionEditPage(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	versions, _ := s.App.Versions()
	v, ok := versions[name]
	if !ok {
		back(w, r, prefix+"/versions", "No such Version")
		return
	}
	var groups []string
	byGroup := map[string][]formField{}
	others := []string{"None"}
	for n := range versions {
		if n != name {
			others = append(others, n)
		}
	}
	sort.Strings(others[1:])
	for _, f := range versionFields {
		if f.Key == "fallback_version" {
			f.Options = others
		}
		ff := formField{field: f}
		switch f.Kind {
		case kindBool:
			ff.Checked = v.Bool(f.Key, false)
		case kindNumber:
			if x := v.FloatOrInf(f.Key); !math.IsInf(x, 1) {
				ff.Value = strconv.FormatFloat(x, 'f', -1, 64)
			}
		case kindPatterns:
			var lines []string
			for _, p := range v.FilterPatterns(f.Key) {
				lines = append(lines, formatPatternLine(p))
			}
			ff.Value = strings.Join(lines, "\n")
		case kindWeightedPatterns:
			var lines []string
			for _, p := range v.WeightedPatterns(f.Key) {
				lines = append(lines, p.Pattern+" | "+strconv.FormatFloat(p.Weight, 'f', -1, 64))
			}
			ff.Value = strings.Join(lines, "\n")
		default:
			ff.Value = v.String(f.Key, "")
		}
		if _, seen := byGroup[f.Group]; !seen {
			groups = append(groups, f.Group)
		}
		byGroup[f.Group] = append(byGroup[f.Group], ff)
	}
	type group struct {
		Name, Help string
		Fields     []formField
	}
	var gs []group
	for _, g := range groups {
		gs = append(gs, group{g, groupHelp[g], byGroup[g]})
	}
	_, active := s.App.Versions()
	s.render(w, r, "version_edit", map[string]any{"Name": name, "Groups": gs, "Active": name == active, "Chips": versionChips(v),
		"Priorities": s.priorityGroups(v), "UsePriorities": v.Bool("enable_scraper_priorities", false)})
}

// priorityRow is a scraper or indexer in the Version editor.
type priorityRow struct {
	Field, Name string
	Points      int
	Enabled     bool
}

type priorityGroup struct {
	Title string
	Rows  []priorityRow
}

// priorityGroups lists the owner's own scrapers and indexers, whatever they
// are called, with the points v gives them.
func (s *Server) priorityGroups(v rank.Version) []priorityGroup {
	c := s.Config.Get()
	torrents, usenet := priorityGroup{Title: "Torrent scrapers"}, priorityGroup{Title: "Usenet indexers"}
	for _, x := range c.ScraperList() {
		torrents.Rows = append(torrents.Rows, priorityRow{"priority_s_" + x.ID, x.Name, int(resolve.Priority(v, x.Name)), x.Enabled})
	}
	for _, x := range c.Indexers {
		usenet.Rows = append(usenet.Rows, priorityRow{"priority_i_" + x.ID, x.Name, int(resolve.Priority(v, x.Name)), x.Enabled})
	}
	var out []priorityGroup
	for _, g := range []priorityGroup{torrents, usenet} {
		if len(g.Rows) > 0 {
			out = append(out, g)
		}
	}
	return out
}

func (s *Server) versionSave(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")
	newName := strings.TrimSpace(r.FormValue("new_name"))
	versions, active := s.App.Versions()
	old, ok := versions[name]
	if !ok {
		back(w, r, prefix+"/versions", "No such Version")
		return
	}
	v := rank.Version{}
	for k, x := range old { // keep fields the editor does not show
		v[k] = x
	}
	for _, f := range versionFields {
		raw := r.FormValue(f.Key)
		switch f.Kind {
		case kindBool:
			v[f.Key] = raw == "on"
		case kindNumber:
			if strings.TrimSpace(raw) == "" {
				v[f.Key] = nil
				continue
			}
			x, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
			if err != nil {
				back(w, r, prefix+"/versions/edit?name="+url.QueryEscape(name), f.Label+" is not a number")
				return
			}
			v[f.Key] = x
		case kindPatterns:
			var list []any
			for _, line := range strings.Split(raw, "\n") {
				if line = strings.TrimSpace(line); line != "" {
					fp := parsePatternLine(line)
					list = append(list, map[string]any{"pattern": fp.Pattern, "source": fp.Source})
				}
			}
			v[f.Key] = list
		case kindWeightedPatterns:
			var list []any
			for _, line := range strings.Split(raw, "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				pat, wt := line, 0.0
				if i := strings.LastIndex(line, "|"); i >= 0 {
					pat = strings.TrimSpace(line[:i])
					wt, _ = strconv.ParseFloat(strings.TrimSpace(line[i+1:]), 64)
				}
				list = append(list, []any{pat, wt})
			}
			v[f.Key] = list
		default:
			v[f.Key] = strings.TrimSpace(raw)
		}
	}
	points := map[string]float64{}
	for _, g := range s.priorityGroups(v) {
		for _, x := range g.Rows {
			if !r.Form.Has(x.Field) {
				continue // added while the page was open
			}
			raw := strings.TrimSpace(r.FormValue(x.Field))
			if raw == "" {
				raw = "0"
			}
			p, err := strconv.Atoi(raw)
			if err != nil {
				back(w, r, prefix+"/versions/edit?name="+url.QueryEscape(name), "The priority of "+x.Name+" is not a whole number")
				return
			}
			points[x.Name] = float64(p)
		}
	}
	if len(points) > 0 {
		resolve.SetPriorities(v, points)
		v["enable_scraper_priorities"] = r.FormValue("enable_scraper_priorities") == "on"
	}
	target := name
	if newName != "" && newName != name {
		if _, taken := versions[newName]; taken {
			back(w, r, prefix+"/versions/edit?name="+url.QueryEscape(name), "A Version named "+newName+" exists")
			return
		}
		target = newName
	}
	if err := s.App.SaveVersion(target, v); err != nil {
		back(w, r, prefix+"/versions/edit?name="+url.QueryEscape(name), err.Error())
		return
	}
	if target != name {
		if active == name {
			s.App.SetActiveVersion(target)
		}
		s.App.DeleteVersion(name)
	}
	back(w, r, prefix+"/versions", "Saved "+target)
}

func (s *Server) logPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "log", map[string]any{"Records": s.App.Records()})
}

type reasonGroup struct {
	Reason string
	Titles []string
}

func (s *Server) logDetailPage(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	rec, ok := s.App.Record(id)
	if !ok {
		back(w, r, prefix+"/log", "That resolve is no longer in the log")
		return
	}
	idx := map[string]int{}
	var groups []reasonGroup
	for _, rj := range rec.Rejected {
		key := rj.Reason
		// Group by reason kind: "Title similarity too low (best=0.42 ..." -> "Title similarity too low".
		if i := strings.IndexAny(key, "(:"); i > 0 {
			key = strings.TrimSpace(key[:i])
		}
		i, seen := idx[key]
		if !seen {
			i = len(groups)
			idx[key] = i
			groups = append(groups, reasonGroup{Reason: key})
		}
		groups[i].Titles = append(groups[i].Titles, rj.Title+"  —  "+rj.Reason)
	}
	sort.SliceStable(groups, func(a, b int) bool { return len(groups[a].Titles) > len(groups[b].Titles) })
	s.render(w, r, "log_detail", map[string]any{"R": rec, "Groups": groups})
}

// otherScore is everything in a total not shown in its own column, so the
// columns add up.
func otherScore(b rank.Breakdown) float64 {
	return b.HDR + b.Country + b.ContentType + b.SeasonMatch + b.EpisodeMatch + b.Pack + b.LanguageCodePenalty + b.ForeignLanguagePenalty +
		b.ExtraAudioBonus + b.AudioDescriptionPenalty + b.ScraperPriority + b.VersionScraperPriority
}

// Filter lines carry their source as a trailing "@source": both (no suffix),
// debrid, nzb, or one debrid account (realdebrid, torbox...).
var patternSources = map[string]bool{"both": true, "debrid": true, "nzb": true,
	"realdebrid": true, "torbox": true, "alldebrid": true, "premiumize": true, "debridlink": true}

func formatPatternLine(p rank.FilterPattern) string {
	if p.Source == "" || p.Source == "both" {
		return p.Pattern
	}
	return p.Pattern + "  @" + p.Source
}

func parsePatternLine(line string) rank.FilterPattern {
	if i := strings.LastIndex(line, " @"); i >= 0 {
		if src := strings.ToLower(strings.TrimSpace(line[i+2:])); patternSources[src] {
			return rank.FilterPattern{Pattern: strings.TrimSpace(line[:i]), Source: src}
		}
	}
	return rank.FilterPattern{Pattern: line, Source: "both"}
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	}
	return 0
}

// logsPage shows the recent log; ?format=json&after=N polls for new lines,
// ?download=1 saves it as text.
func (s *Server) logsPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if s.Logs == nil {
		s.render(w, r, "logs", map[string]any{})
		return
	}
	after, _ := strconv.Atoi(q.Get("after"))
	level := q.Get("level")
	if level == "" {
		level = "info"
	}
	switch {
	case q.Get("download") == "1":
		s.logsDownload(w, r, true)
	case q.Get("format") == "json":
		lines, last := s.Logs.Query(after, level, q.Get("q"), 500)
		if lines == nil {
			lines = []logbuf.Line{}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(map[string]any{"lines": lines, "last": last})
	default:
		s.render(w, r, "logs", map[string]any{"Level": level, "Query": q.Get("q")})
	}
}
