package main

import (
	"net/url"

	"github.com/zab1996/clyde-instant/internal/budget"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/scrape"
)

// scraperRules are each kind's request allowance. Local services (Zilean,
// Comet, Jackett on the LAN) can take more than public ones.
var scraperRules = map[string]budget.Rule{
	"torrentio": {PerSecond: 1, Burst: 3},
	"stremio":   {PerSecond: 2, Burst: 4},
	"zilean":    {PerSecond: 5, Burst: 10},
	"jackett":   {PerSecond: 3, Burst: 8}, // local; .torrent links count too
}

// buildSources makes the enabled scrapers and puts each under the request
// budget (by host:port, so services sharing an address are kept apart).
func buildSources(list []config.Scraper) []scrape.Source {
	var out []scrape.Source
	for _, sc := range list {
		if !sc.Enabled {
			continue
		}
		src := scrape.FromConfig(sc.Type, sc.Name, sc.URL, sc.APIKey)
		if src == nil {
			continue
		}
		if rule, ok := scraperRules[sc.Type]; ok && sc.URL != "" {
			if u, err := url.Parse(scrape.StremioBase(sc.URL)); err == nil && u.Host != "" {
				budget.Default.Register("Scraper "+src.Name(), rule, u.Host)
			}
		}
		out = append(out, src)
	}
	return out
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
