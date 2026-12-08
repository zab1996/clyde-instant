package scrape

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// Jackett searches every indexer of a Jackett instance by text, as Clyde
// does. Results with only a .torrent link keep it (TorrentURL); its hash is
// fetched only when the release is about to be tried.
type Jackett struct{ Instance, URL, APIKey string }

func (j *Jackett) Name() string { return j.Instance }

func (j *Jackett) Search(ctx context.Context, q Query) ([]Result, error) {
	queries := []string{strings.TrimSpace(fmt.Sprintf("%s %d", q.Title, q.Year))}
	if q.IsEpisode() {
		queries = []string{fmt.Sprintf("%s S%02dE%02d", q.Title, q.Season, q.Episode), fmt.Sprintf("%s S%02d", q.Title, q.Season)}
	}
	var out []Result
	seen := map[string]bool{}
	var firstErr error
	for _, query := range queries {
		v := url.Values{"apikey": {j.APIKey}, "Query": {query}}
		var body struct {
			Results []struct {
				Title     string  `json:"Title"`
				Size      float64 `json:"Size"`
				Seeders   int     `json:"Seeders"`
				Tracker   string  `json:"Tracker"`
				MagnetURI string  `json:"MagnetUri"`
				InfoHash  string  `json:"InfoHash"`
				Link      string  `json:"Link"`
			} `json:"Results"`
		}
		if err := getJSON(ctx, strings.TrimRight(j.URL, "/")+"/api/v2.0/indexers/all/results?"+v.Encode(), nil, &body); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", j.Instance, err)
			}
			continue
		}
		for _, r := range body.Results {
			h := NormalizeHash(r.InfoHash)
			if h == "" {
				h = hashFromMagnet(r.MagnetURI)
			}
			if h == "" && strings.HasPrefix(strings.ToLower(r.MagnetURI), "magnet:") {
				continue // a magnet without a usable hash
			}
			key := h
			if key == "" {
				key = r.Link // the hash comes later, from the .torrent
			}
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			src := j.Instance
			if r.Tracker != "" {
				src += " - " + r.Tracker
			}
			res := Result{Title: r.Title, SizeGB: gb(r.Size), Source: src, Indexer: r.Tracker, Seeders: r.Seeders,
				InfoHash: h, ScraperType: "Jackett"}
			if h != "" {
				res.Magnet = "magnet:?xt=urn:btih:" + h
			} else {
				res.TorrentURL = r.Link
			}
			out = append(out, res)
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}
