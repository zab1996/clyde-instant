package webui

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/resolve"
	"github.com/zab1996/clyde-instant/internal/scrape"
)

// Saving the sources: keys, Usenet providers, indexers and scrapers.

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

func indexerFromForm(r *http.Request) config.Indexer {
	ix := config.Indexer{Name: strings.TrimSpace(r.FormValue("name")), URL: strings.TrimSpace(r.FormValue("url")),
		APIKey: strings.TrimSpace(r.FormValue("api_key")), Enabled: r.FormValue("enabled") == "on"}
	if n, err := strconv.Atoi(strings.TrimSpace(r.FormValue("daily_limit"))); err == nil && n > 0 {
		ix.DailyLimit = n
	}
	if ix.Name == "" {
		ix.Name = ix.URL
	}
	return ix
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
	if sc.URL != "" {
		if u, err := url.Parse(scrape.StremioBase(sc.URL)); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return "", errors.New("the scraper's URL must start with http:// or https://")
		}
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
