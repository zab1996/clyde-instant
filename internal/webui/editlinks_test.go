package webui

import (
	"html"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/rank"
)

// The Edit and Add links, followed as a browser does, open their form on the
// same page.
func TestEditAndAddLinksOpenTheirForm(t *testing.T) {
	s, _, h, cookie := newTest(t)
	if err := s.Config.Update(func(c *config.Config) error {
		c.Usenet = []config.UsenetProvider{{ID: "u1", Name: "News", Host: "news.example.com", Port: 563, Connections: 10, Enabled: true}}
		c.Indexers = []config.Indexer{{ID: "i1", Name: "Geek", URL: "https://api.example.com", APIKey: "k", Enabled: true}}
		c.Scrapers = []config.Scraper{{ID: "s1", Name: "Zilean_1", Type: "zilean", URL: "http://zilean.example", Enabled: true}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ key, param, id string }{{"usenet", "usenet", "u1"}, {"scrapers", "scraper", "s1"}, {"indexers", "indexer", "i1"}} {
		pages := []string{"/instant/settings?section=" + x.key}
		if x.key != "scrapers" { // the wizard leaves those at their defaults
			pages = append(pages, "/instant/setup?step=sources")
		}
		for _, page := range pages {
			body := get200(t, h, cookie, page)
			links := regexp.MustCompile(`href="(\?[^"]*`+x.param+`=(new|`+x.id+`))"`).FindAllStringSubmatch(body, -1)
			if len(links) != 2 {
				t.Fatalf("%s: links %v", page, links)
			}
			for _, l := range links {
				path, _, _ := strings.Cut(page, "?")
				got := get200(t, h, cookie, path+html.UnescapeString(l[1]))
				want := `name="id" value="` + strings.TrimPrefix(l[2], "new") + `"`
				if !strings.Contains(got, `action="/instant/settings/`+x.key+`"`) || !strings.Contains(got, want) || !strings.Contains(got, ">Cancel<") {
					t.Errorf("%s: %s does not open its form", page, l[1])
				}
			}
		}
	}
}

// Names are the owner's to choose: a renamed scraper or indexer keeps its
// priority in every Version.
func TestRenameKeepsPriority(t *testing.T) {
	s, app, h, cookie := newTest(t)
	s.Config.Update(func(c *config.Config) error {
		c.Indexers = []config.Indexer{{ID: "i1", Name: "NZBGeek", URL: "https://api.example.com", APIKey: "k", Enabled: true}}
		return nil
	})
	app.versions["flat"] = rank.Version{"NZBGeek_1": 40.0, "Nyaa_1": 20.0, "bitrate_weight": 5.0}
	app.versions["own"] = rank.Version{"scraper_priorities": map[string]any{"NZBGeek_1": 7.0, "Nyaa_1": 3.0}}
	post(t, h, cookie, "/instant/settings/indexers", url.Values{"id": {"i1"}, "name": {"My - favourite"}, "url": {"https://api.example.com"}, "enabled": {"on"}})
	post(t, h, cookie, "/instant/settings/scrapers", url.Values{"id": {"nyaa"}, "type": {"nyaa"}, "name": {"Anime site"}, "enabled": {"on"}})
	if n := s.Config.Get().Indexers[0].Name; n != "My-favourite" {
		t.Fatalf("name %q", n)
	}
	want := rank.Version{"My-favourite": 40.0, "Anime site": 20.0, "bitrate_weight": 5.0}
	if got := app.versions["flat"]; !reflect.DeepEqual(got, want) {
		t.Errorf("flat: %v", got)
	}
	if got := app.versions["own"]["scraper_priorities"]; !reflect.DeepEqual(got, map[string]any{"My-favourite": 7.0, "Anime site": 3.0}) {
		t.Errorf("own: %v", got)
	}
}

func TestVersionEditorSetsPriorities(t *testing.T) {
	s, app, h, cookie := newTest(t)
	s.Config.Update(func(c *config.Config) error {
		c.Indexers = []config.Indexer{{ID: "i1", Name: "My own indexer", URL: "https://a.example", Enabled: true}, {ID: "i2", Name: "NZBGeek", URL: "https://b.example"}}
		return nil
	})
	app.versions["1080p"]["NZBGeek_1"] = 40.0
	page := get200(t, h, cookie, "/instant/versions/edit?name=1080p")
	for _, want := range []string{"My own indexer", `name="priority_i_i1" value="0"`, `name="priority_i_i2" value="40"`, `name="priority_s_nyaa" value="0"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the editor lacks %s", want)
		}
	}
	form := url.Values{"name": {"1080p"}, "new_name": {"1080p"}, "max_resolution": {"1080p"}, "enable_scraper_priorities": {"on"},
		"priority_i_i1": {"25"}, "priority_i_i2": {"30"}, "priority_s_nyaa": {""}, "priority_s_torrentio": {"0"}}
	post(t, h, cookie, "/instant/versions/edit", form)
	v := app.versions["1080p"]
	if v["My own indexer"] != 25.0 || v["NZBGeek_1"] != 30.0 || v["enable_scraper_priorities"] != true {
		t.Errorf("saved %v", v)
	}
	for _, k := range []string{"NZBGeek", "Nyaa_1", "Torrentio_1"} {
		if _, ok := v[k]; ok {
			t.Errorf("%s should not have been added", k)
		}
	}
	form.Set("priority_i_i1", "lots")
	form.Set("priority_i_i2", "1")
	post(t, h, cookie, "/instant/versions/edit", form)
	if app.versions["1080p"]["NZBGeek_1"] != 30.0 {
		t.Error("a bad number should save nothing")
	}
}
