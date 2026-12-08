package subtitles

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/zab1996/clyde-instant/internal/lang"
)

// SubDL (subdl.com): searched by IMDb id; downloads are zips. A free key
// allows 2,000 requests a day.
type SubDL struct {
	Key            string
	Base, Download string // defaults: the public API and download hosts
}

func (s *SubDL) Name() string { return "SubDL" }

func (s *SubDL) Search(ctx context.Context, q Query, l lang.Language) ([]Candidate, error) {
	base, dl := s.Base, s.Download
	if base == "" {
		base = "https://api.subdl.com/api/v1"
	}
	if dl == "" {
		dl = "https://dl.subdl.com"
	}
	v := url.Values{"api_key": {s.Key}, "imdb_id": {q.IMDbID}, "languages": {strings.ToUpper(l.Code1)}, "subs_per_page": {"30"}}
	if q.IsEpisode() {
		v.Set("type", "tv")
		v.Set("season_number", strconv.Itoa(q.Season))
		v.Set("episode_number", strconv.Itoa(q.Episode))
		v.Set("full_season", "0")
	} else {
		v.Set("type", "movie")
	}
	body, status, err := get(ctx, base+"/subtitles?"+v.Encode(), map[string]string{"Accept": "application/json"})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, httpErr("SubDL", status)
	}
	var doc struct {
		Status    bool   `json:"status"`
		Error     string `json:"error"`
		Subtitles []struct {
			ReleaseName string `json:"release_name"`
			Name        string `json:"name"`
			URL         string `json:"url"`
			Language    string `json:"language"`
			Lang        string `json:"lang"`
			HI          bool   `json:"hi"`
			Season      int    `json:"season"`
			Episode     int    `json:"episode"`
			FullSeason  bool   `json:"full_season"`
		} `json:"subtitles"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("SubDL: %w", err)
	}
	if !doc.Status && len(doc.Subtitles) == 0 {
		return nil, nil // "not found" comes back as status false
	}
	var out []Candidate
	for _, d := range doc.Subtitles {
		if d.URL == "" || d.FullSeason || !(lang.Same(d.Language, l.Code1) || lang.Same(d.Lang, l.Code1)) {
			continue
		}
		if q.IsEpisode() && d.Episode != 0 && (d.Season != q.Season || d.Episode != q.Episode) {
			continue
		}
		link := dl + d.URL
		out = append(out, Candidate{Provider: s.Name(), ID: d.URL, Lang: l, Release: d.ReleaseName, HI: d.HI,
			fetch: func(ctx context.Context) ([]byte, error) {
				data, status, err := get(ctx, link, nil)
				if err == nil && status != http.StatusOK {
					err = httpErr("SubDL download", status)
				}
				return data, err
			}})
	}
	return out, nil
}
