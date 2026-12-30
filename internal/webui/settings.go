package webui

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/budget"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/lang"
)

var keyNames = []struct{ Key, Label, Help string }{
	{"tmdb", "TMDB API key", "Catalogue, search and artwork. Free from themoviedb.org/settings/api."},
	{"tvdb", "TVDB API key", "TV episode lists and orders. From thetvdb.com/dashboard/account/apikey."},
	{"realdebrid", "Real-Debrid API token", "From real-debrid.com/apitoken."},
	{"torbox", "TorBox API key", "From torbox.app settings."},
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
	data := map[string]any{"C": c, "Return": ret, "Keys": s.keyRows(), "SubLangs": lang.All()}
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
	{Key: "subtitles", Title: "Subtitles", Sub: "Automatic subtitles for whatever plays", Group: "Media", Icon: "subs"},
	{Key: "storage", Title: "Storage", Sub: "Usenet cache and repackaging folders", Group: "System", Icon: "disk"},
	{Key: "limits", Title: "Request limits", Sub: "What each service was asked today", Group: "System", Icon: "gauge"},
	{Key: "plex", Title: "Plex", Sub: "This server's registration with plex.tv", Group: "System", Icon: "plex"},
	{Key: "backup", Title: "Backup", Sub: "Save your settings, or bring them back", Group: "System", Icon: "disk"},
}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("section")
	if key == "rows" { // where they were before the Users page
		http.Redirect(w, r, usersURL(r.URL.Query().Get("user")), http.StatusFound)
		return
	}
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
			c.Server.MoviesName = strings.TrimSpace(r.FormValue("movies_name"))
			c.Server.TVName = strings.TrimSpace(r.FormValue("tv_name"))
			c.Server.Listen = strings.TrimSpace(r.FormValue("listen"))
			c.Server.Publish = lines(r.FormValue("publish"))
			port, perr := strconv.Atoi(strings.TrimSpace(r.FormValue("remote_port")))
			switch {
			case strings.TrimSpace(r.FormValue("remote_port")) == "":
				c.Server.RemotePort = 0
			case perr != nil || port < 1 || port > 65535:
				return fmt.Errorf("remote access port: a number from 1 to 65535, or empty for off")
			default:
				c.Server.RemotePort = port
			}
			c.Server.TimeZone = strings.TrimSpace(r.FormValue("time_zone"))
			return nil
		})
		msg = "Server settings saved"
	case "timezone": // from the browser, when none is set and the machine says UTC
		tz := strings.TrimSpace(r.FormValue("time_zone"))
		err = s.Config.Update(func(c *config.Config) error {
			if c.Server.TimeZone == "" && needsZone() {
				c.Server.TimeZone = tz
			}
			return nil
		})
		msg = "Time zone saved"
	case "storage":
		err = s.saveStorage(r)
		msg = "Storage saved"
	case "playback":
		err = s.Config.Update(func(c *config.Config) error {
			c.Playback.DirectPlayOnly = r.FormValue("direct_play_only") == "on"
			c.Playback.ConvertBrowserAudio = r.FormValue("convert_browser_audio") == "on"
			switch e := r.FormValue("video_encoder"); e {
			case "", "cpu", "nvidia", "vaapi":
				c.Playback.VideoEncoder = e
			default:
				return fmt.Errorf("unknown video encoder %q", e)
			}
			return nil
		})
		msg = "Playback saved"
	case "posters":
		err = s.Config.Update(func(c *config.Config) error {
			u := strings.TrimSpace(r.FormValue("poster_url"))
			if err := config.CheckPosterURL(u); err != nil {
				return err
			}
			c.PosterURL = u
			return nil
		})
		msg = "Posters saved"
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

func buildable(list []config.Scraper) []config.Scraper {
	var out []config.Scraper
	for _, sc := range list {
		if sc.Enabled {
			out = append(out, sc)
		}
	}
	return out
}

// needsZone: no time zone is set and this machine reports UTC, which usually
// means a container started without TZ.
func needsZone() bool {
	_, off := time.Now().Zone()
	return off == 0 && (time.Local == time.UTC || time.Local.String() == "UTC" || time.Local.String() == "Local")
}
