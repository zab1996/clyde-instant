package scrape

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// Zilean searches a Zilean instance (DMM's hash lists: what debrid users
// have cached) by title, year, season and episode.
type Zilean struct{ Instance, URL string }

func (z *Zilean) Name() string { return z.Instance }

func (z *Zilean) Search(ctx context.Context, q Query) ([]Result, error) {
	v := url.Values{"Query": {q.Title}}
	if q.IsEpisode() {
		v.Set("Season", strconv.Itoa(q.Season))
		if q.Episode > 0 {
			v.Set("Episode", strconv.Itoa(q.Episode))
		}
	} else if q.Year > 0 {
		v.Set("Year", strconv.Itoa(q.Year))
	}
	var items []struct {
		RawTitle string          `json:"raw_title"`
		Size     json.RawMessage `json:"size"`
		InfoHash string          `json:"info_hash"`
	}
	if err := getJSON(ctx, strings.TrimRight(z.URL, "/")+"/dmm/filtered?"+v.Encode(), nil, &items); err != nil {
		return nil, fmt.Errorf("%s: %w", z.Instance, err)
	}
	var out []Result
	for _, it := range items {
		h := NormalizeHash(it.InfoHash)
		if h == "" || it.RawTitle == "" {
			continue
		}
		bytes, _ := strconv.ParseFloat(strings.Trim(string(it.Size), `"`), 64)
		out = append(out, Result{Title: it.RawTitle, SizeGB: gb(bytes), Source: z.Instance, InfoHash: h,
			Magnet: "magnet:?xt=urn:btih:" + h, ScraperType: "Zilean"})
	}
	return out, nil
}
