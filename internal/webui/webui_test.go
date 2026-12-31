package webui

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/logbuf"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/library"
	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/resolve"
)

type fakeApp struct {
	versions map[string]rank.Version
	active   string
	keys     map[string]string
	pins     [2]string
}

func (f *fakeApp) Status(context.Context) Status {
	return Status{ServerName: "Clyde Instant", MachineID: "abc", Owner: "owner", TokenOK: true, ActiveVersion: f.active,
		Connections: []string{"http://127.0.0.1:32450"}, Providers: []ProviderStatus{{Name: "TorBox", Configured: true}}}
}
func (f *fakeApp) Streams() []StreamStatus {
	return []StreamStatus{{Title: "Dune: Part Two", Year: 2024, Product: "Plex for Windows", Device: "DESKTOP",
		Mode: "Direct play", State: "playing", Release: "Dune.2024.1080p", Provider: "torbox", Video: "1080p HEVC",
		Audio: "EAC3 5.1", PositionMs: 754000, DurationMs: 9960000, Bytes: 1 << 30, Rate: 3 << 20, Started: time.Now()}}
}
func (f *fakeApp) Plays(context.Context) []PlayStatus {
	return []PlayStatus{{At: time.Now(), Title: "Severance S02E03", User: "kact", Product: "Plex for Roku", Release: "Severance.S02E03.1080p",
		Provider: "Usenet", Remote: true, PositionMs: 2800000, DurationMs: 2900000, Watched: true}}
}
func (f *fakeApp) Records() []resolve.Record {
	return []resolve.Record{{ID: 1, Movie: "Dune: Part Two", Year: 2024, Version: "1080p", At: time.Now(), Took: time.Second,
		Scraped: 3, Chosen: "Dune.2024.1080p", Provider: "torbox",
		Ranked:   []resolve.Ranked{{Title: "Dune.2024.1080p", SizeGB: 19.4, Score: rank.Breakdown{Total: 410}}},
		Rejected: []resolve.Rejected{{Title: "Dune.2024.2160p", Reason: "Resolution mismatch (max: 1080p, wanted: ==)"}},
		Attempts: []resolve.Attempt{{Release: "Dune.2024.1080p", Provider: "torbox"}}}}
}
func (f *fakeApp) Record(id int) (resolve.Record, bool)        { r := f.Records(); return r[0], id == 1 }
func (f *fakeApp) Versions() (map[string]rank.Version, string) { return f.versions, f.active }
func (f *fakeApp) SaveVersion(n string, v rank.Version) error  { f.versions[n] = v; return nil }
func (f *fakeApp) RenameVersion(from, to string, v rank.Version) error {
	delete(f.versions, from)
	f.versions[to] = v
	return nil
}
func (f *fakeApp) DeleteVersion(n string) error                  { delete(f.versions, n); return nil }
func (f *fakeApp) SetActiveVersion(n string) error               { f.active = n; return nil }
func (f *fakeApp) Library() *library.Library                     { return nil }
func (f *fakeApp) Pin(key, release string) error                 { f.pins = [2]string{key, release}; return nil }
func (f *fakeApp) Resolve(context.Context, *catalog.Movie) error { return nil }
func (f *fakeApp) Keys() map[string]bool {
	out := map[string]bool{}
	for k, v := range f.keys {
		out[k] = v != ""
	}
	return out
}
func (f *fakeApp) SetKey(n, v string) error { f.keys[n] = v; return nil }

func newTest(t *testing.T) (*Server, *fakeApp, http.Handler, *http.Cookie) {
	app := &fakeApp{versions: map[string]rank.Version{"1080p": {"max_resolution": "1080p", "resolution_wanted": "==",
		"filter_out":          []any{map[string]any{"pattern": "CAM", "source": "both"}},
		"preferred_filter_in": []any{[]any{"REMUX", 100.0}}}}, active: "1080p", keys: map[string]string{"tmdb": "x"}}
	dir := t.TempDir()
	store, err := config.Open(filepath.Join(dir, "config.json"), func() config.Config {
		c := config.Defaults(dir)
		c.SetupDone = true
		return c
	})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{App: app, MachineID: "abc", Config: store, DataDir: dir,
		Authorize: func(context.Context, string) (bool, error) { return true, nil }}
	h := s.Handler()
	rec := httptest.NewRecorder()
	s.newSession(rec)
	return s, app, h, rec.Result().Cookies()[0]
}

func TestPagesRender(t *testing.T) {
	_, _, h, cookie := newTest(t)
	for _, path := range []string{"/instant/", "/instant/library", "/instant/versions", "/instant/versions/edit?name=1080p",
		"/instant/log", "/instant/log/1", "/instant/settings", "/instant/settings?usenet=new",
		"/instant/settings?indexer=new", "/instant/setup", "/instant/setup?step=sources&usenet=new",
		"/instant/setup?step=metadata", "/instant/setup?step=storage", "/instant/settings?section=backup",
		"/instant/settings?section=playback"} {
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "</html>") {
			t.Errorf("%s: %d\n%s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestStreamsPartial(t *testing.T) {
	_, _, h, cookie := newTest(t)
	req := httptest.NewRequest("GET", "/instant/?partial=streams", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, want := range []string{"Dune: Part Two", "Direct play", "torbox", "Plex for Windows", "12:34", "1.0 GB"} {
		if !strings.Contains(body, want) {
			t.Errorf("streams partial lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "</html>") {
		t.Error("partial rendered the whole page")
	}
}

// Home lists what was played, not titles whose release was only looked up.
func TestRecentPlaysArePlays(t *testing.T) {
	_, _, h, cookie := newTest(t)
	req := httptest.NewRequest("GET", "/instant/", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	_, recent, _ := strings.Cut(rec.Body.String(), "Recent plays")
	for _, want := range []string{"Severance S02E03", "kact", "Plex for Roku", "Watched"} {
		if !strings.Contains(recent, want) {
			t.Errorf("recent plays lack %q:\n%s", want, recent)
		}
	}
	if strings.Contains(recent, "Dune") {
		t.Error("a title only looked up is listed as played")
	}
}

func TestSignInRequired(t *testing.T) {
	_, _, h, _ := newTest(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/instant/versions", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/instant/login" {
		t.Errorf("unsigned request: %d %s", rec.Code, rec.Header().Get("Location"))
	}
}

func TestVersionSaveRoundTrip(t *testing.T) {
	_, app, h, cookie := newTest(t)
	form := url.Values{"name": {"1080p"}, "new_name": {"1080p"}, "max_resolution": {"2160p"}, "resolution_wanted": {"<="},
		"min_size_gb": {"2"}, "max_size_gb": {""},
		"filter_out_pattern": {"CAM", "", "TS"}, "filter_out_source": {"both", "both", "torbox"},
		"preferred_filter_in_pattern": {"REMUX"}, "preferred_filter_in_weight": {"150"}}
	req := httptest.NewRequest("POST", "/instant/versions/edit", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	req.Host = "example.com"
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	v := app.versions["1080p"]
	if v.String("max_resolution", "") != "2160p" || v.Float("min_size_gb", 0) != 2 || v["max_size_gb"] != nil {
		t.Errorf("saved %v", v)
	}
	if fo := v.FilterPatterns("filter_out"); len(fo) != 2 || fo[1].Pattern != "TS" || fo[1].Source != "torbox" || fo[0].Source != "both" {
		t.Errorf("filter_out %v", fo)
	}
	if wp := v.WeightedPatterns("preferred_filter_in"); len(wp) != 1 || wp[0].Pattern != "REMUX" || wp[0].Weight != 150 {
		t.Errorf("preferred %v", wp)
	}
}

func TestCrossSitePostRefused(t *testing.T) {
	_, _, h, cookie := newTest(t)
	req := httptest.NewRequest("POST", "/instant/settings/keys", strings.NewReader("tmdb=y"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://evil.example")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-site post: %d", rec.Code)
	}
}

// The editor offers each debrid account that is set up, and keeps the
// account a filter already has.
func TestFilterRowsOfferAccounts(t *testing.T) {
	_, app, h, cookie := newTest(t)
	app.keys["torbox"] = "k"
	app.versions["1080p"]["filter_out"] = []any{map[string]any{"pattern": "CAM", "source": "realdebrid"}}
	req := httptest.NewRequest("GET", "/instant/versions/edit?name=1080p", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, want := range []string{`value="torbox"`, `value="realdebrid" selected`, `value="nzb"`, `name="filter_out_pattern" value="CAM"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(body, `value="alldebrid"`) {
		t.Error("an account that is not set up is offered")
	}
}

// post sends a same-origin form post as the signed-in owner.
func post(t *testing.T, h http.Handler, cookie *http.Cookie, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSettingsSections(t *testing.T) {
	s, _, h, cookie := newTest(t)
	ret := "/instant/settings"
	rec := post(t, h, cookie, "/instant/settings/server", url.Values{"return": {ret}, "name": {"Den"}, "movies_name": {" Films "}, "tv_name": {""},
		"listen": {"0.0.0.0:32451"}, "publish": {"http://192.168.1.5:32451\nhttp://127.0.0.1:32451\n"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("server save: %d", rec.Code)
	}
	c := s.Config.Get()
	if c.Server.Name != "Den" || c.Server.Listen != "0.0.0.0:32451" || len(c.Server.Publish) != 2 || c.Server.MoviesName != "Films" || c.Server.TVName != "" {
		t.Errorf("server = %+v", c.Server)
	}

	rec = post(t, h, cookie, "/instant/settings/server", url.Values{"return": {ret}, "name": {"Den"}, "listen": {"nope"}})
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "Not+saved") {
		t.Errorf("bad listen accepted: %s", loc)
	}

	dir := t.TempDir()
	post(t, h, cookie, "/instant/settings/storage", url.Values{"return": {ret}, "cache_dir": {filepath.Join(dir, "c")},
		"segments_dir": {filepath.Join(dir, "s")}, "cache_max_gb": {"100"}})
	post(t, h, cookie, "/instant/settings/playback", url.Values{"return": {ret}, "direct_play_only": {"on"}})
	c = s.Config.Get()
	if !c.Playback.DirectPlayOnly || c.Storage.CacheMaxGB != 100 || c.Storage.CacheDir != filepath.Join(dir, "c") {
		t.Errorf("storage = %+v %+v", c.Storage, c.Playback)
	}

	const poster = "https://btttr.cc/poster/imdb/poster-default/{imdb_id}.jpg"
	post(t, h, cookie, "/instant/settings/posters", url.Values{"return": {ret}, "poster_url": {" " + poster + " "}})
	for _, bad := range []string{"btttr.cc/{imdb_id}.jpg", "https://btttr.cc/poster.jpg"} {
		rec = post(t, h, cookie, "/instant/settings/posters", url.Values{"return": {ret}, "poster_url": {bad}})
		if loc := rec.Header().Get("Location"); !strings.Contains(loc, "Not+saved") {
			t.Errorf("bad poster address %q accepted: %s", bad, loc)
		}
	}
	if got := s.Config.Get().PosterURL; got != poster {
		t.Errorf("poster address = %q", got)
	}

	post(t, h, cookie, "/instant/settings/usenet", url.Values{"return": {ret}, "name": {"Main"}, "host": {"news.example.com"},
		"port": {"563"}, "tls": {"on"}, "username": {"u"}, "password": {"secret"}, "connections": {"20"}, "enabled": {"on"}})
	c = s.Config.Get()
	if len(c.Usenet) != 1 || c.Usenet[0].Password != "secret" || !c.Usenet[0].TLS || c.Usenet[0].ID == "" {
		t.Fatalf("usenet = %+v", c.Usenet)
	}
	// Editing with an empty password keeps the saved one.
	id := c.Usenet[0].ID
	post(t, h, cookie, "/instant/settings/usenet", url.Values{"return": {ret}, "id": {id}, "name": {"Main"},
		"host": {"news.example.com"}, "port": {"563"}, "connections": {"30"}, "backfill": {"on"}, "enabled": {"on"}})
	c = s.Config.Get()
	if c.Usenet[0].Password != "secret" || c.Usenet[0].Connections != 30 || !c.Usenet[0].Backfill {
		t.Errorf("edited usenet = %+v", c.Usenet[0])
	}
	post(t, h, cookie, "/instant/settings/usenet", url.Values{"return": {ret}, "id": {id}, "action": {"delete"}})
	if n := len(s.Config.Get().Usenet); n != 0 {
		t.Errorf("after delete: %d providers", n)
	}

	post(t, h, cookie, "/instant/settings/indexers", url.Values{"return": {ret}, "name": {"Geek"},
		"url": {"https://api.nzbgeek.info"}, "api_key": {"k"}, "enabled": {"on"}})
	if ix := s.Config.Get().Indexers; len(ix) != 1 || ix[0].APIKey != "k" {
		t.Errorf("indexers = %+v", ix)
	}
}

func TestReturnStaysOnSite(t *testing.T) {
	_, _, h, cookie := newTest(t)
	rec := post(t, h, cookie, "/instant/settings/keys", url.Values{"return": {"https://evil.example/"}})
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/instant/settings") {
		t.Errorf("redirected off-site: %s", loc)
	}
}

func TestSetupGate(t *testing.T) {
	s, _, h, cookie := newTest(t)
	s.Config.Update(func(c *config.Config) error { c.SetupDone = false; return nil })
	req := httptest.NewRequest("GET", "/instant/library", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/instant/setup" {
		t.Errorf("unfinished setup: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	// Finishing needs a source: the fake app only has a TMDB key.
	rec = post(t, h, cookie, "/instant/setup/finish", nil)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "step=sources") || s.Config.Get().SetupDone {
		t.Errorf("finished without a source: %s", loc)
	}
	s.App.SetKey("torbox", "k")
	post(t, h, cookie, "/instant/setup/finish", nil)
	if !s.Config.Get().SetupDone {
		t.Error("setup not finished with TMDB + TorBox")
	}
}

func TestTestEndpoint(t *testing.T) {
	_, _, h, cookie := newTest(t)
	rec := post(t, h, cookie, "/instant/test", url.Values{"kind": {"key"}, "name": {"realdebrid"}})
	var out struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.OK || !strings.Contains(out.Message, "no key") {
		t.Errorf("empty key test: %s", rec.Body.String())
	}
}

func TestSubtitlesSettings(t *testing.T) {
	s, _, h, cookie := newTest(t)
	ret := "/instant/settings"
	post(t, h, cookie, "/instant/settings/subtitles", url.Values{"return": {ret}, "api_key": {"K"},
		"username": {"me"}, "password": {"pw"}, "languages": {"EN, fr"}})
	post(t, h, cookie, "/instant/settings/subtitles", url.Values{"return": {ret}, "username": {"me"}, "languages": {"en"}})
	c := s.Config.Get().Subs
	if c.APIKey != "K" || c.Username != "me" || c.Password != "pw" || len(c.Languages) != 1 || c.Languages[0] != "en" {
		t.Errorf("subs = %+v", c)
	}
	if !strings.Contains(get200(t, h, cookie, "/instant/settings?section=subtitles"), "OpenSubtitles") {
		t.Error("settings page lacks the OpenSubtitles section")
	}
}

func get200(t *testing.T, h http.Handler, cookie *http.Cookie, path string) string {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("%s: %d", path, rec.Code)
	}
	return rec.Body.String()
}

func TestSubtitleSwitchesAndLanguages(t *testing.T) {
	s, _, h, cookie := newTest(t)
	ret := "/instant/settings?section=subtitles"
	for _, tc := range []struct {
		form url.Values
		want string
	}{
		{url.Values{"subs_on": {"always"}}, "always"},
		{url.Values{"subs_on": {"foreign"}}, ""},
		{url.Values{"subs_on": {"never"}}, "never"},
		{url.Values{"always_on": {"on"}, "foreign_on": {"on"}}, "always"},
		{url.Values{"foreign_on": {"on"}}, ""},
		{url.Values{}, "never"},
	} {
		tc.form.Set("return", ret)
		tc.form.Set("languages", "fr,EN,fr,xx")
		post(t, h, cookie, "/instant/settings/subtitles", tc.form)
		c := s.Config.Get().Subs
		if c.Select != tc.want {
			t.Errorf("%v: select = %q, want %q", tc.form, c.Select, tc.want)
		}
		if strings.Join(c.Languages, ",") != "fr,en" {
			t.Errorf("languages = %v, want fr,en (deduped, unknown dropped)", c.Languages)
		}
	}
	if body := get200(t, h, cookie, ret); !strings.Contains(body, `<option value="nl">Dutch</option>`) || !strings.Contains(body, `name="subs_on" value="foreign"`) {
		t.Error("subtitles page lacks the language picker or the switch")
	}
}

func TestScraperSettings(t *testing.T) {
	s, _, h, cookie := newTest(t)
	ret := "/instant/settings?section=scrapers"
	if n := len(s.Config.Get().ScraperList()); n != 2 {
		t.Fatalf("defaults: %d scrapers, want Torrentio and Nyaa", n)
	}
	post(t, h, cookie, "/instant/settings/scrapers", url.Values{"return": {ret}, "type": {"stremio"}, "name": {"Comet_1"},
		"url": {"http://192.168.1.5:8000/SECRETCONFIG/manifest.json"}, "enabled": {"on"}})
	list := s.Config.Get().ScraperList()
	if len(list) != 3 || list[2].Name != "Comet_1" {
		t.Fatalf("after add: %+v", list)
	}
	body := get200(t, h, cookie, ret)
	if strings.Contains(body, "SECRETCONFIG") || !strings.Contains(body, "http://192.168.1.5:8000/…") {
		t.Error("the add-on URL's configuration must not be shown")
	}
	// Editing without a URL keeps the saved one.
	post(t, h, cookie, "/instant/settings/scrapers", url.Values{"return": {ret}, "id": {list[2].ID}, "type": {"stremio"}, "name": {"Comet_1"}})
	if got := s.Config.Get().ScraperList()[2]; got.URL == "" || got.Enabled {
		t.Errorf("after edit: %+v (URL kept, now disabled)", got)
	}
	post(t, h, cookie, "/instant/settings/scrapers", url.Values{"return": {ret}, "id": {list[0].ID}, "action": {"delete"}})
	if n := len(s.Config.Get().ScraperList()); n != 2 {
		t.Errorf("after delete: %d", n)
	}
}

func TestSignInSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ui_sessions.json")
	a := &Server{SessionsPath: path}
	a.init()
	rec := httptest.NewRecorder()
	a.newSession(rec)
	cookie := rec.Result().Cookies()[0]
	if raw, _ := os.ReadFile(path); strings.Contains(string(raw), cookie.Value) {
		t.Fatal("the sessions file must hold hashes, not the cookie")
	}
	b := &Server{SessionsPath: path} // a restart
	b.init()
	req := httptest.NewRequest("GET", "/instant/", nil)
	req.AddCookie(cookie)
	if !b.signedIn(req) {
		t.Fatal("signed out by a restart")
	}
}

// The Logs page's script reads lower-case keys; the JSON must have them.
func TestLogsJSONMatchesThePage(t *testing.T) {
	s, _, h, cookie := newTest(t)
	s.Logs = logbuf.New(10)
	slog.New(slog.NewTextHandler(s.Logs, nil)).Warn("scraper failed", "scraper", "Comet_1")
	body := get200(t, h, cookie, "/instant/logs?format=json&level=info")
	for _, k := range []string{`"level":"WARN"`, `"msg":"scraper failed"`, `"text":"scraper=Comet_1"`} {
		if !strings.Contains(body, k) {
			t.Errorf("JSON lacks %s: %s", k, body)
		}
	}
	page := get200(t, h, cookie, "/instant/logs")
	if !strings.Contains(page, "l.level") || strings.Contains(page, "l.Level") {
		t.Error("the page script must read the JSON's lower-case keys")
	}
}

func TestLibraryRowsSettings(t *testing.T) {
	s, _, h, cookie := newTest(t)
	ret := "/instant/users"
	rows := func() []config.LibraryRow { return s.Config.Get().RowsFor("tv") }
	n := len(rows())
	post(t, h, cookie, "/instant/settings/rows", url.Values{"return": {ret}, "library": {"tv"}, "action": {"add"},
		"kind": {"genre"}, "genre": {"16"}, "title": {"Animation"}, "sort": {"rating"}})
	got := rows()
	if len(got) != n+1 || got[n].Genre != 16 || got[n].Title != "Animation" || got[n].Sort != "rating" || !got[n].Enabled {
		t.Fatalf("after add: %+v", got)
	}
	id := got[n].ID
	post(t, h, cookie, "/instant/settings/rows", url.Values{"return": {ret}, "library": {"tv"}, "action": {"order"}, "order": {func() string {
		ids := []string{}
		for _, r := range got[:n-1] {
			ids = append(ids, r.ID)
		}
		return strings.Join(append(ids, id, got[n-1].ID), ",")
	}()}})
	post(t, h, cookie, "/instant/settings/rows", url.Values{"return": {ret}, "library": {"tv"}, "action": {"toggle"}, "id": {id}})
	post(t, h, cookie, "/instant/settings/rows", url.Values{"return": {ret}, "library": {"tv"}, "action": {"rename"}, "id": {id}, "title": {"Cartoons"}})
	got = rows()
	if got[n-1].ID != id || got[n-1].Enabled || got[n-1].Title != "Cartoons" {
		t.Fatalf("after up/toggle/rename: %+v", got[n-1])
	}
	// A movies-only kind cannot go in TV.
	rec := post(t, h, cookie, "/instant/settings/rows", url.Values{"return": {ret}, "library": {"tv"}, "action": {"add"}, "kind": {"new_digital"}})
	if loc, _ := url.QueryUnescape(rec.Header().Get("Location")); !strings.Contains(loc, "Not saved") {
		t.Errorf("new_digital in TV should be refused: %s", loc)
	}
	post(t, h, cookie, "/instant/settings/rows", url.Values{"return": {ret}, "library": {"tv"}, "action": {"delete"}, "id": {id}})
	post(t, h, cookie, "/instant/settings/rows", url.Values{"return": {ret}, "library": {"movies"}, "action": {"add"}, "kind": {"tmdb_list"},
		"list": {"https://www.themoviedb.org/list/8295-best-of-the-90s"}})
	if m := s.Config.Get().RowsFor("movies"); m[len(m)-1].List != "8295" {
		t.Errorf("list id from a pasted address: %+v", m[len(m)-1])
	}
	post(t, h, cookie, "/instant/settings/rows", url.Values{"return": {ret}, "library": {"tv"}, "action": {"add"}, "kind": {"mdblist"},
		"mdblist": {"https://mdblist.com/lists/someone/best-shows/"}})
	if tv := rows(); tv[len(tv)-1].Kind != "mdblist" || tv[len(tv)-1].List != "someone/best-shows" {
		t.Errorf("MDBList path from a pasted address: %+v", tv[len(tv)-1])
	}
	rec = post(t, h, cookie, "/instant/settings/rows", url.Values{"return": {ret}, "library": {"tv"}, "action": {"add"}, "kind": {"mdblist"}, "mdblist": {"nonsense"}})
	if loc, _ := url.QueryUnescape(rec.Header().Get("Location")); !strings.Contains(loc, "Not saved") {
		t.Errorf("a bad MDBList address should be refused: %s", loc)
	}
	post(t, h, cookie, "/instant/settings/rows", url.Values{"return": {ret}, "library": {"tv"}, "action": {"reset"}})
	if len(rows()) != len(config.DefaultTVRows()) {
		t.Error("reset should restore the defaults")
	}
	if body := get200(t, h, cookie, ret); !strings.Contains(body, "Add a row") || !strings.Contains(body, "Streaming region") {
		t.Error("rows page incomplete")
	}
}
