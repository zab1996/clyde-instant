package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/zab1996/clyde-instant/internal/budget"
	"github.com/zab1996/clyde-instant/internal/check"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/resolve"
	"github.com/zab1996/clyde-instant/internal/scrape"
	"github.com/zab1996/clyde-instant/internal/subtitles"
)

var keyNames = []struct{ Key, Label, Help string }{
	{"tmdb", "TMDB API key", "Catalogue, search and artwork. Free from themoviedb.org/settings/api."},
	{"tvdb", "TVDB API key", "TV episode lists and orders. From thetvdb.com/dashboard/account/apikey."},
	{"realdebrid", "Real-Debrid API token", "From real-debrid.com/apitoken."},
	{"torbox", "TorBox API key", "From torbox.app settings."},
}

// setupSteps are the wizard's pages, after Plex sign-in (which claims the
// server) has already happened.
var setupSteps = []struct{ Key, Num, Title string }{
	{"plex", "1", "Your Plex server"},
	{"sources", "2", "Connect your services"},
	{"metadata", "3", "Metadata"},
	{"versions", "3a", "Versions"},
	{"subtitles", "4", "Subtitles"},
	{"review", "5", "Review & start"},
}

type keyRow struct {
	Key, Label, Help string
	Set              bool
}

func (s *Server) keyRows(only ...string) []keyRow {
	set := s.App.Keys()
	var rows []keyRow
	for _, k := range keyNames {
		if len(only) > 0 && !contains(only, k.Key) {
			continue
		}
		rows = append(rows, keyRow{k.Key, k.Label, k.Help, set[k.Key]})
	}
	return rows
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// settingsData is what the shared settings sections render from.
func (s *Server) settingsData(r *http.Request, ret string) map[string]any {
	c := s.Config.Get()
	data := map[string]any{"C": c, "Return": ret, "Keys": s.keyRows(), "SubLangs": subtitles.Languages()}
	q := r.URL.Query()
	if id := q.Get("usenet"); id != "" {
		p := config.UsenetProvider{Port: 563, TLS: true, Connections: 20, Enabled: true}
		for _, x := range c.Usenet {
			if x.ID == id {
				p = x
			}
		}
		data["EditUsenet"] = p
	}
	data["Scrapers"] = c.ScraperList()
	data["ScraperTypes"] = config.ScraperTypes
	if id := q.Get("scraper"); id != "" {
		sc := config.Scraper{Enabled: true, Type: "zilean"}
		for _, x := range c.ScraperList() {
			if x.ID == id {
				sc = x
			}
		}
		data["EditScraper"] = sc
	}
	if id := q.Get("indexer"); id != "" {
		ix := config.Indexer{Enabled: true}
		for _, x := range c.Indexers {
			if x.ID == id {
				ix = x
			}
		}
		data["EditIndexer"] = ix
	}
	return data
}

// settingsSection is one entry of the Settings sidebar.
type settingsSection struct {
	Key, Title, Sub, Group, Icon string
	Dot                          string // "ok", "off" or "" (no dot)
}

var settingsSections = []settingsSection{
	{Key: "server", Title: "Server", Sub: "Name in Plex apps and the addresses they connect to", Group: "General", Icon: "server"},
	{Key: "playback", Title: "Playback", Sub: "How Plex apps play what Clyde Instant streams", Group: "General", Icon: "play"},
	{Key: "debrid", Title: "Debrid accounts", Sub: "Real-Debrid and TorBox: cached torrents play instantly", Group: "Sources", Icon: "cloud"},
	{Key: "scrapers", Title: "Scrapers", Sub: "Where torrents for the debrid accounts are found", Group: "Sources", Icon: "search"},
	{Key: "usenet", Title: "Usenet providers", Sub: "Servers releases are streamed from", Group: "Sources", Icon: "net"},
	{Key: "indexers", Title: "Indexers", Sub: "Newznab indexers searched for Usenet releases", Group: "Sources", Icon: "net"},
	{Key: "metadata", Title: "Metadata", Sub: "TMDB for the catalogue, TVDB for episode orders", Group: "Media", Icon: "film"},
	{Key: "rows", Title: "Library rows", Sub: "The rows of the Movies and TV Shows libraries in Plex", Group: "Media", Icon: "film"},
	{Key: "subtitles", Title: "Subtitles", Sub: "Automatic subtitles for whatever plays", Group: "Media", Icon: "subs"},
	{Key: "storage", Title: "Storage", Sub: "Usenet cache and repackaging folders", Group: "System", Icon: "disk"},
	{Key: "limits", Title: "Request limits", Sub: "What each service was asked today", Group: "System", Icon: "gauge"},
	{Key: "plex", Title: "Plex", Sub: "This server's registration with plex.tv", Group: "System", Icon: "plex"},
}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("section")
	cur := settingsSections[0]
	for _, sec := range settingsSections {
		if sec.Key == key {
			cur = sec
		}
	}
	data := s.settingsData(r, prefix+"/settings?section="+cur.Key)
	data["Q"] = template.URL("section=" + cur.Key + "&") // a fixed key; plain text would be escaped
	st := s.App.Status(r.Context())
	data["S"] = st
	data["IndexerUse"] = indexerUse(st)
	if cur.Key == "rows" {
		rows := s.rowsPageData(r.Context(), r.URL.Query().Get("user"))
		data["Rows"] = rows
		if rows.User != "" {
			data["Return"] = prefix + "/settings?section=rows&user=" + url.QueryEscape(rows.User)
		}
	}
	switch cur.Key {
	case "debrid":
		data["Keys"], data["KeysTitle"] = s.keyRows("realdebrid", "torbox"), "Debrid accounts"
	case "metadata":
		data["Keys"], data["KeysTitle"] = s.keyRows("tmdb", "tvdb"), "Metadata keys"
	}
	c, keys := s.Config.Get(), s.App.Keys()
	dots := map[string]bool{
		"debrid":    keys["realdebrid"] || keys["torbox"],
		"scrapers":  len(buildable(c.ScraperList())) > 0,
		"usenet":    hasEnabledUsenet(c),
		"indexers":  hasEnabledIndexer(c),
		"metadata":  keys["tmdb"],
		"subtitles": c.Subs.Auto && c.Subs.AnyProvider(),
	}
	var secs []settingsSection
	for _, sec := range settingsSections {
		if ok, has := dots[sec.Key]; has {
			sec.Dot = map[bool]string{true: "ok", false: "off"}[ok]
		}
		secs = append(secs, sec)
	}
	data["Sections"], data["Cur"] = secs, cur
	s.render(w, r, "settings", data)
}

func (s *Server) setupPage(w http.ResponseWriter, r *http.Request) {
	step := r.URL.Query().Get("step")
	idx := 0
	for i, st := range setupSteps {
		if st.Key == step {
			idx = i
		}
	}
	data := s.settingsData(r, prefix+"/setup?step="+setupSteps[idx].Key)
	data["Q"] = template.URL("step=" + setupSteps[idx].Key + "&") // a fixed key; plain text would be escaped
	data["Steps"] = setupSteps
	data["Cur"] = setupSteps[idx]
	data["Step"] = idx
	data["StepKey"] = setupSteps[idx].Key
	if idx > 0 {
		data["Prev"] = setupSteps[idx-1].Key
	}
	if idx < len(setupSteps)-1 {
		data["Next"] = setupSteps[idx+1].Key
	}
	st := s.App.Status(r.Context())
	data["S"] = st
	data["IndexerUse"] = indexerUse(st)
	switch setupSteps[idx].Key {
	case "sources":
		data["Keys"] = s.keyRows("realdebrid", "torbox")
		c := s.Config.Get()
		data["UseUsenet"] = len(c.Usenet) > 0 || len(c.Indexers) > 0 || r.URL.Query().Get("usenet") != "" || r.URL.Query().Get("indexer") != ""
	case "metadata":
		data["Keys"] = s.keyRows("tmdb", "tvdb")
	case "versions":
		data["Rows"] = s.versionRows()
		data["Return"] = prefix + "/setup?step=versions"
	case "review":
		data["Checks"] = s.setupChecks()
	}
	s.render(w, r, "setup", data)
}

// setupCheck is one line of the wizard's review step.
type setupCheck struct {
	Title, Detail, Step string
	OK, Required        bool
}

func (s *Server) setupChecks() []setupCheck {
	c, keys := s.Config.Get(), s.App.Keys()
	debrid := keys["realdebrid"] || keys["torbox"]
	usenet := hasEnabledUsenet(c)
	_, active := s.App.Versions()
	src := "none yet"
	switch {
	case debrid && usenet:
		src = "debrid and Usenet"
	case debrid:
		src = "debrid"
	case usenet:
		src = "Usenet"
	}
	subs := "off"
	if c.Subs.Auto && c.Subs.AnyProvider() {
		subs = "automatic: " + strings.Join(c.Subs.Languages, ", ")
	}
	return []setupCheck{
		{"Plex", "Registered as " + c.Server.Name, "plex", true, true},
		{"Somewhere to stream from", "Sources: " + src, "sources", debrid || usenet, true},
		{"Usenet indexer", "Needed only with Usenet", "sources", !usenet || hasEnabledIndexer(c), usenet},
		{"TMDB key", "The catalogue and search", "metadata", keys["tmdb"], true},
		{"TVDB key", "Episode orders (optional)", "metadata", keys["tvdb"], false},
		{"Active Version", active, "versions", active != "", true},
		{"Subtitles", subs, "subtitles", c.Subs.Auto && c.Subs.AnyProvider(), false},
	}
}

// setupFinish checks the minimum (a TMDB key and somewhere to stream from)
// and leaves the wizard.
func (s *Server) setupFinish(w http.ResponseWriter, r *http.Request) {
	c := s.Config.Get()
	keys := s.App.Keys()
	switch {
	case !keys["tmdb"]:
		back(w, r, prefix+"/setup?step=metadata", "Add a TMDB key first: the catalogue comes from TMDB.")
		return
	case !keys["realdebrid"] && !keys["torbox"] && !hasEnabledUsenet(c):
		back(w, r, prefix+"/setup?step=sources", "Add a debrid account or a Usenet provider first.")
		return
	case hasEnabledUsenet(c) && !hasEnabledIndexer(c):
		back(w, r, prefix+"/setup?step=sources", "Usenet needs at least one Newznab indexer.")
		return
	}
	if err := s.Config.Update(func(c *config.Config) error { c.SetupDone = true; return nil }); err != nil {
		back(w, r, prefix+"/setup?step=review", err.Error())
		return
	}
	back(w, r, prefix+"/", "Clyde Instant is set up. Open any Plex app and pick this server.")
}

func hasEnabledUsenet(c config.Config) bool {
	for _, p := range c.Usenet {
		if p.Enabled {
			return true
		}
	}
	return false
}

func hasEnabledIndexer(c config.Config) bool {
	for _, ix := range c.Indexers {
		if ix.Enabled {
			return true
		}
	}
	return false
}

// returnTo is where a settings form goes back to: the settings page or a
// wizard step, never another site.
func returnTo(r *http.Request) string {
	ret := r.FormValue("return")
	if !strings.HasPrefix(ret, prefix+"/") || strings.HasPrefix(ret, "//") {
		return prefix + "/settings"
	}
	return ret
}

func (s *Server) settingsSave(w http.ResponseWriter, r *http.Request) {
	ret := returnTo(r)
	var msg string
	var err error
	switch r.PathValue("section") {
	case "server":
		err = s.Config.Update(func(c *config.Config) error {
			c.Server.Name = strings.TrimSpace(r.FormValue("name"))
			c.Server.Listen = strings.TrimSpace(r.FormValue("listen"))
			c.Server.Publish = lines(r.FormValue("publish"))
			return nil
		})
		msg = "Server settings saved"
	case "storage":
		err = s.saveStorage(r)
		msg = "Storage saved"
	case "playback":
		err = s.Config.Update(func(c *config.Config) error {
			c.Playback.DirectPlayOnly = r.FormValue("direct_play_only") == "on"
			return nil
		})
		msg = "Playback saved"
	case "keys":
		msg, err = s.saveKeys(r)
	case "usenet":
		msg, err = s.saveUsenet(r)
	case "indexers":
		msg, err = s.saveIndexer(r)
	case "scrapers":
		msg, err = s.saveScraper(r)
	case "rows":
		msg, err = s.saveRows(r)
	case "usenet_mode":
		err = s.Config.Update(func(c *config.Config) error {
			c.UsenetMode = ""
			if r.FormValue("usenet_mode") == "priority" {
				c.UsenetMode = "priority"
			}
			return nil
		})
		msg = "Usenet mode saved"
	case "subtitles":
		err = s.Config.Update(func(c *config.Config) error {
			c.Subs = keepSubSecrets(subsFromForm(r), c.Subs, r)
			return nil
		})
		msg = "Subtitles saved"
	default:
		http.NotFound(w, r)
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "application/json") { // dragged rows save in place
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			msg = "Not saved: " + err.Error()
		}
		json.NewEncoder(w).Encode(map[string]string{"message": msg})
		return
	}
	if err != nil {
		back(w, r, ret, "Not saved: "+err.Error())
		return
	}
	back(w, r, stripEdit(ret), msg)
}

// stripEdit drops the open editor from a return URL after a save.
func stripEdit(ret string) string {
	path, q, ok := strings.Cut(ret, "?")
	if !ok {
		return ret
	}
	var kept []string
	for _, kv := range strings.Split(q, "&") {
		if !strings.HasPrefix(kv, "usenet=") && !strings.HasPrefix(kv, "indexer=") && !strings.HasPrefix(kv, "scraper=") && !strings.HasPrefix(kv, "msg=") {
			kept = append(kept, kv)
		}
	}
	if len(kept) == 0 {
		return path
	}
	return path + "?" + strings.Join(kept, "&")
}

func lines(s string) []string {
	var out []string
	for _, l := range strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == ',' }) {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func (s *Server) saveStorage(r *http.Request) error {
	cache := strings.TrimSpace(r.FormValue("cache_dir"))
	segs := strings.TrimSpace(r.FormValue("segments_dir"))
	gb, err := strconv.Atoi(strings.TrimSpace(r.FormValue("cache_max_gb")))
	if err != nil {
		return errors.New("cache size must be a whole number of GB")
	}
	for _, dir := range []string{cache, segs} {
		if err := writable(dir); err != nil {
			return err
		}
	}
	return s.Config.Update(func(c *config.Config) error {
		c.Storage.CacheDir, c.Storage.SegmentsDir, c.Storage.CacheMaxGB = cache, segs, gb
		return nil
	})
}

// writable makes dir if needed and proves Clyde Instant can write in it.
func writable(dir string) error {
	if dir == "" {
		return errors.New("folder is empty")
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("%s: use a full path", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".clydeinstant-write-test-*")
	if err != nil {
		return fmt.Errorf("cannot write in %s: %w", dir, err)
	}
	f.Close()
	return os.Remove(f.Name())
}

func (s *Server) saveKeys(r *http.Request) (string, error) {
	changed := 0
	for _, k := range keyNames {
		if r.FormValue("clear_"+k.Key) == "on" {
			if err := s.App.SetKey(k.Key, ""); err != nil {
				return "", err
			}
			changed++
			continue
		}
		if v := strings.TrimSpace(r.FormValue(k.Key)); v != "" {
			if err := s.App.SetKey(k.Key, v); err != nil {
				return "", err
			}
			changed++
		}
	}
	return fmt.Sprintf("Saved %d key change(s)", changed), nil
}

func (s *Server) saveUsenet(r *http.Request) (string, error) {
	id := r.FormValue("id")
	if r.FormValue("action") == "delete" {
		return "Provider removed", s.Config.Update(func(c *config.Config) error {
			c.Usenet = removeUsenet(c.Usenet, id)
			return nil
		})
	}
	p, err := usenetFromForm(r)
	if err != nil {
		return "", err
	}
	return "Provider saved", s.Config.Update(func(c *config.Config) error {
		for i, x := range c.Usenet {
			if x.ID == id && id != "" {
				if p.Password == "" {
					p.Password = x.Password
				}
				p.ID = id
				c.Usenet[i] = p
				return nil
			}
		}
		p.ID = config.NewID()
		c.Usenet = append(c.Usenet, p)
		return nil
	})
}

func removeUsenet(list []config.UsenetProvider, id string) []config.UsenetProvider {
	out := list[:0]
	for _, x := range list {
		if x.ID != id {
			out = append(out, x)
		}
	}
	return out
}

func usenetFromForm(r *http.Request) (config.UsenetProvider, error) {
	port, err := strconv.Atoi(strings.TrimSpace(r.FormValue("port")))
	if err != nil {
		return config.UsenetProvider{}, errors.New("port must be a number")
	}
	conns, err := strconv.Atoi(strings.TrimSpace(r.FormValue("connections")))
	if err != nil {
		return config.UsenetProvider{}, errors.New("connections must be a number")
	}
	prio, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("priority")))
	p := config.UsenetProvider{
		Name: strings.TrimSpace(r.FormValue("name")), Host: strings.TrimSpace(r.FormValue("host")),
		Port: port, TLS: r.FormValue("tls") == "on", Username: strings.TrimSpace(r.FormValue("username")),
		Password: r.FormValue("password"), Connections: conns, Priority: prio,
		Backfill: r.FormValue("backfill") == "on", Enabled: r.FormValue("enabled") == "on",
	}
	if p.Name == "" {
		p.Name = p.Host
	}
	return p, nil
}

func (s *Server) saveIndexer(r *http.Request) (string, error) {
	id := r.FormValue("id")
	if r.FormValue("action") == "delete" {
		return "Indexer removed", s.Config.Update(func(c *config.Config) error {
			out := c.Indexers[:0]
			for _, x := range c.Indexers {
				if x.ID != id {
					out = append(out, x)
				}
			}
			c.Indexers = out
			return nil
		})
	}
	ix, was := indexerFromForm(r), ""
	ix.Name = sourceName(ix.Name)
	err := s.Config.Update(func(c *config.Config) error {
		for i, x := range c.Indexers {
			if x.ID == id && id != "" {
				if ix.APIKey == "" {
					ix.APIKey = x.APIKey
				}
				ix.ID, was = id, x.Name
				c.Indexers[i] = ix
				return nil
			}
		}
		ix.ID = config.NewID()
		c.Indexers = append(c.Indexers, ix)
		return nil
	})
	if err == nil {
		err = s.renamePriorities(was, ix.Name)
	}
	return "Indexer saved", err
}

// sourceName keeps " - " out of a name: it separates a scraper from the site
// a result came from.
func sourceName(n string) string { return strings.ReplaceAll(n, " - ", "-") }

// renamePriorities moves a renamed scraper's or indexer's priority to its new
// name in every Version.
func (s *Server) renamePriorities(from, to string) error {
	if from == "" || from == to {
		return nil
	}
	var inUse []string
	c := s.Config.Get()
	for _, x := range c.ScraperList() {
		inUse = append(inUse, x.Name)
	}
	for _, x := range c.Indexers {
		inUse = append(inUse, x.Name)
	}
	versions, _ := s.App.Versions()
	for name, v := range versions {
		if nv, changed := resolve.RenamePriority(v, from, to, inUse); changed {
			if err := s.App.SaveVersion(name, nv); err != nil {
				return fmt.Errorf("the new name is saved, but Version %s still has the old one: %w", name, err)
			}
		}
	}
	return nil
}

func (s *Server) saveScraper(r *http.Request) (string, error) {
	id := r.FormValue("id")
	if r.FormValue("action") == "delete" {
		return "Scraper removed", s.Config.Update(func(c *config.Config) error {
			out := []config.Scraper{}
			for _, x := range c.ScraperList() {
				if x.ID != id {
					out = append(out, x)
				}
			}
			c.Scrapers = out
			return nil
		})
	}
	sc := scraperFromForm(r)
	if sc.Type != "torrentio" && sc.Type != "nyaa" && sc.URL == "" && id == "" {
		return "", errors.New("the scraper needs a URL")
	}
	sc.Name = sourceName(sc.Name)
	was := ""
	err := s.Config.Update(func(c *config.Config) error {
		list := append([]config.Scraper{}, c.ScraperList()...)
		for i, x := range list {
			if x.ID == id && id != "" {
				if sc.URL == "" {
					sc.URL = x.URL
				}
				if sc.APIKey == "" {
					sc.APIKey = x.APIKey
				}
				sc.ID, was = id, x.Name
				list[i] = sc
				c.Scrapers = list
				return nil
			}
		}
		sc.ID = config.NewID()
		c.Scrapers = append(list, sc)
		return nil
	})
	if err == nil {
		err = s.renamePriorities(was, sc.Name)
	}
	return "Scraper saved", err
}

func scraperFromForm(r *http.Request) config.Scraper {
	sc := config.Scraper{Name: strings.TrimSpace(r.FormValue("name")), Type: r.FormValue("type"),
		URL: strings.TrimSpace(r.FormValue("url")), APIKey: strings.TrimSpace(r.FormValue("api_key")), Enabled: r.FormValue("enabled") == "on"}
	valid := false
	for _, t := range config.ScraperTypes {
		valid = valid || t.Type == sc.Type
	}
	if !valid {
		sc.Type = "stremio"
	}
	if sc.Name == "" {
		sc.Name = strings.ToUpper(sc.Type[:1]) + sc.Type[1:] + "_1"
	}
	return sc
}

// testScraper searches one well-known film to prove the scraper answers.
func testScraper(ctx context.Context, sc config.Scraper) (string, error) {
	src := scrape.FromConfig(sc.Type, sc.Name, sc.URL, sc.APIKey)
	if src == nil {
		return "", errors.New("unknown scraper type")
	}
	if sc.Type == "nyaa" {
		rs, err := src.(scrape.NyaaSource).Nyaa(ctx, "Frieren")
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Nyaa answered: %d releases for Frieren (used for anime only)", len(rs)), nil
	}
	rs, err := src.Search(ctx, scrape.Query{IMDbID: "tt0133093", Title: "The Matrix", Year: 1999})
	if err != nil {
		return "", err
	}
	if len(rs) == 0 {
		return "", errors.New("answered, but found nothing for The Matrix (1999)")
	}
	return fmt.Sprintf("%s answered: %d releases for The Matrix (1999)", src.Name(), len(rs)), nil
}

// shortURL shows where a scraper points without the path, which for
// Stremio add-ons holds configuration and debrid tokens.
func shortURL(u string) string {
	if u == "" {
		return ""
	}
	p, err := url.Parse(scrape.StremioBase(u))
	if err != nil || p.Host == "" {
		return "set"
	}
	if strings.Trim(p.Path, "/") != "" {
		return p.Scheme + "://" + p.Host + "/…"
	}
	return p.Scheme + "://" + p.Host
}

func indexerFromForm(r *http.Request) config.Indexer {
	prio, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("priority")))
	ix := config.Indexer{Name: strings.TrimSpace(r.FormValue("name")), URL: strings.TrimSpace(r.FormValue("url")),
		APIKey: strings.TrimSpace(r.FormValue("api_key")), Priority: prio, Enabled: r.FormValue("enabled") == "on"}
	if n, err := strconv.Atoi(strings.TrimSpace(r.FormValue("daily_limit"))); err == nil && n > 0 {
		ix.DailyLimit = n
	}
	if ix.Name == "" {
		ix.Name = ix.URL
	}
	return ix
}

// keepSubSecrets keeps saved keys and passwords a form left empty, and
// drops the ones whose Remove box is ticked.
func keepSubSecrets(o, old config.Subtitles, r *http.Request) config.Subtitles {
	keep := func(v *string, saved, clear string) {
		if r.FormValue(clear) == "on" {
			*v = ""
		} else if *v == "" {
			*v = saved
		}
	}
	keep(&o.APIKey, old.APIKey, "clear")
	if r.FormValue("clear") == "on" {
		o.Username, o.Password = "", ""
	} else if o.Password == "" && o.Username == old.Username {
		o.Password = old.Password
	}
	keep(&o.SubDLKey, old.SubDLKey, "clear_subdl")
	keep(&o.SubSourceKey, old.SubSourceKey, "clear_subsource")
	return o
}

// testSubtitleProvider searches one well-known film (or, for Gestdown, an
// episode) to prove the provider answers and accepts the key.
func testSubtitleProvider(ctx context.Context, kind string, o config.Subtitles) (string, error) {
	en, _ := subtitles.Find("en")
	q := subtitles.Query{IMDbID: "tt0133093", Title: "The Matrix", Year: 1999}
	var p subtitles.Provider
	switch kind {
	case "subdl":
		if o.SubDLKey == "" {
			return "", errors.New("paste a SubDL key first")
		}
		p = &subtitles.SubDL{Key: o.SubDLKey}
	case "subsource":
		if o.SubSourceKey == "" {
			return "", errors.New("paste a SubSource key first")
		}
		p = &subtitles.SubSource{Key: o.SubSourceKey}
	case "tvsubtitles":
		p = &subtitles.TVsubtitles{}
		q = subtitles.Query{IMDbID: "tt0903747", Title: "Breaking Bad", Year: 2008, Season: 1, Episode: 1}
	default:
		p = &subtitles.Gestdown{}
		q = subtitles.Query{IMDbID: "tt0903747", TVDBID: 81189, Title: "Breaking Bad", Season: 1, Episode: 1}
	}
	cs, err := p.Search(ctx, q, en)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s answered: %d English subtitles for %s", p.Name(), len(cs), q.Title), nil
}

func subsFromForm(r *http.Request) config.Subtitles {
	var langs []string
	seen := map[string]bool{}
	for _, l := range strings.FieldsFunc(r.FormValue("languages"), func(r rune) bool { return r == ',' || r == ' ' }) {
		if lang, ok := subtitles.Find(l); ok && !seen[lang.Code1] {
			seen[lang.Code1] = true
			langs = append(langs, lang.Code1)
		}
	}
	hi := r.FormValue("hearing_impaired")
	if hi != "prefer" && hi != "avoid" {
		hi = ""
	}
	return config.Subtitles{APIKey: strings.TrimSpace(r.FormValue("api_key")),
		Username: strings.TrimSpace(r.FormValue("username")), Password: r.FormValue("password"), Languages: langs,
		Auto: r.FormValue("auto") == "on", AddWhenEmbedded: r.FormValue("add_when_embedded") == "on", HearingImpaired: hi,
		SubDLKey: strings.TrimSpace(r.FormValue("subdl_key")), SubSourceKey: strings.TrimSpace(r.FormValue("subsource_key")),
		Gestdown: r.FormValue("gestdown") == "on", TVsubtitles: r.FormValue("tvsubtitles") == "on", Select: selectMode(r)}
}

// testAction runs a Test button against the values in its form, falling
// back to the saved secret when a password or key field was left empty.
func (s *Server) testAction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c := s.Config.Get()
	var msg string
	var err error
	switch r.FormValue("kind") {
	case "key":
		name := r.FormValue("name")
		v := strings.TrimSpace(r.FormValue("value"))
		if v == "" {
			v = c.Keys[name]
		}
		msg, err = check.Key(ctx, name, v)
	case "usenet":
		var p config.UsenetProvider
		if p, err = usenetFromForm(r); err == nil {
			for _, x := range c.Usenet {
				if x.ID == r.FormValue("id") && p.Password == "" {
					p.Password = x.Password
				}
			}
			msg, err = check.Usenet(ctx, p)
		}
	case "subtitles":
		o := keepSubSecrets(subsFromForm(r), c.Subs, r)
		msg, err = check.OpenSubtitles(ctx, o)
	case "scraper":
		sc := scraperFromForm(r)
		for _, x := range c.ScraperList() {
			if x.ID == r.FormValue("id") {
				if sc.URL == "" {
					sc.URL = x.URL
				}
				if sc.APIKey == "" {
					sc.APIKey = x.APIKey
				}
			}
		}
		sc.Enabled = true
		msg, err = testScraper(ctx, sc)
	case "subdl", "subsource", "gestdown", "tvsubtitles":
		o := keepSubSecrets(subsFromForm(r), c.Subs, r)
		msg, err = testSubtitleProvider(ctx, r.FormValue("kind"), o)
	case "indexer":
		ix := indexerFromForm(r)
		for _, x := range c.Indexers {
			if x.ID == r.FormValue("id") && ix.APIKey == "" {
				ix.APIKey = x.APIKey
			}
		}
		msg, err = check.Newznab(ctx, ix)
	default:
		err = errors.New("unknown test")
	}
	out := map[string]any{"ok": err == nil, "message": msg}
	if err != nil {
		out["message"] = err.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// indexerUse is today's request budget per indexer name.
func indexerUse(st Status) map[string]budget.Stat {
	use := map[string]budget.Stat{}
	for _, b := range st.Budget {
		if name, ok := strings.CutPrefix(b.Name, "Indexer "); ok {
			use[name] = b
		}
	}
	return use
}

// selectMode reads the two switches: always on, else on for audio in
// another language (""), else never (only listed).
func selectMode(r *http.Request) string {
	switch {
	case r.FormValue("always_on") == "on":
		return "always"
	case r.FormValue("foreign_on") == "on":
		return ""
	}
	return "never"
}

func buildable(list []config.Scraper) []config.Scraper {
	var out []config.Scraper
	for _, sc := range list {
		if sc.Enabled {
			out = append(out, sc)
		}
	}
	return out
}
