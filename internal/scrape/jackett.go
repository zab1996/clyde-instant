package scrape

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
)

// Jackett searches every indexer of a Jackett instance by text, as Clyde
// does. Results with only a .torrent link keep it (TorrentURL); its hash is
// fetched only when the release is about to be tried.
type Jackett struct{ Instance, URL, APIKey string }

func (j *Jackett) Name() string { return j.Instance }

func (j *Jackett) Search(ctx context.Context, q Query) ([]Result, error) {
	if !q.IsEpisode() {
		return j.query(ctx, strings.TrimSpace(fmt.Sprintf("%s %d", q.Title, q.Year)))
	}
	// The episode and its season at once; the season's answer is the same
	// for every episode of it.
	season := fmt.Sprintf("%s S%02d", q.Title, q.Season)
	answers := make([][]Result, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	wg.Go(func() { answers[0], errs[0] = j.query(ctx, fmt.Sprintf("%s S%02dE%02d", q.Title, q.Season, q.Episode)) })
	wg.Go(func() {
		answers[1], errs[1] = Reuse("jackett|"+j.URL+"|"+season, func() ([]Result, error) { return j.query(ctx, season) })
	})
	wg.Wait()
	var out []Result
	seen := map[string]bool{}
	for _, rs := range answers {
		for _, r := range rs {
			key := r.InfoHash
			if key == "" {
				key = r.TorrentURL
			}
			if !seen[key] {
				seen[key] = true
				out = append(out, r)
			}
		}
	}
	if len(out) == 0 {
		if err := cmp.Or(errs[0], errs[1]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// query is one text search over every indexer of the instance.
func (j *Jackett) query(ctx context.Context, query string) ([]Result, error) {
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
		return nil, fmt.Errorf("%s: %w", j.Instance, err)
	}
	var out []Result
	seen := map[string]bool{}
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
	return out, nil
}
