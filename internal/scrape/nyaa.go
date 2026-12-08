package scrape

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/zab1996/clyde-instant/internal/redact"
)

// NyaaURL is nyaa.si, the main index of anime torrents.
const NyaaURL = "https://nyaa.si"

// Nyaa searches nyaa.si (English-translated anime) through its RSS feed.
// Its torrents are debrid-only here like Torrentio's: no swarm is joined.
func (c *Client) Nyaa(ctx context.Context, query string) ([]Result, error) {
	q := url.Values{"page": {"rss"}, "q": {query}, "c": {"1_2"}, "f": {"0"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, NyaaURL+"/?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("nyaa: %w", redact.Err(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("nyaa: HTTP %d", resp.StatusCode)
	}
	var feed struct {
		Items []struct {
			Title    string `xml:"title"`
			InfoHash string `xml:"https://nyaa.si/xmlns/nyaa infoHash"`
			Size     string `xml:"https://nyaa.si/xmlns/nyaa size"`
			Seeders  int    `xml:"https://nyaa.si/xmlns/nyaa seeders"`
		} `xml:"channel>item"`
	}
	if err := xml.NewDecoder(resp.Body).Decode(&feed); err != nil {
		return nil, fmt.Errorf("nyaa: %w", err)
	}
	var out []Result
	for _, it := range feed.Items {
		if it.InfoHash == "" || it.Title == "" {
			continue
		}
		out = append(out, Result{Title: it.Title, SizeGB: round2(nyaaSize(it.Size)), Source: "Nyaa", Indexer: "Nyaa", ScraperType: "Nyaa",
			Magnet:   "magnet:?xt=urn:btih:" + it.InfoHash + "&dn=" + url.QueryEscape(it.Title),
			InfoHash: strings.ToLower(it.InfoHash), Seeders: it.Seeders})
	}
	return out, nil
}

// nyaaSize reads "528.7 GiB" / "350.2 MiB" as GB (binary, like Torrentio's).
func nyaaSize(s string) float64 {
	f := strings.Fields(s)
	if len(f) != 2 {
		return 0
	}
	n, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0
	}
	switch strings.ToLower(f[1]) {
	case "tib":
		return n * 1024
	case "gib":
		return n
	case "mib":
		return n / 1024
	case "kib":
		return n / (1024 * 1024)
	}
	return 0
}

// NyaaSource is nyaa.si as a configured scraper. It answers anime searches
// only (the resolver asks it by absolute episode number), so Search is empty.
type NyaaSource struct {
	*Client
	Instance string
}

func (n NyaaSource) Name() string                                    { return n.Instance }
func (n NyaaSource) Search(context.Context, Query) ([]Result, error) { return nil, nil }
