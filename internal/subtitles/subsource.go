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

// SubSource (subsource.net): find the title (one entry per TV season), then
// list its subtitles in a language and match the release names. Free keys
// allow 60 requests a minute.
type SubSource struct {
	Key  string
	Base string // default https://api.subsource.net/api/v1
}

func (s *SubSource) Name() string { return "SubSource" }

func (s *SubSource) base() string {
	if s.Base != "" {
		return s.Base
	}
	return "https://api.subsource.net/api/v1"
}

func (s *SubSource) call(ctx context.Context, path string, v url.Values, out any) error {
	u := s.base() + path
	if len(v) > 0 {
		u += "?" + v.Encode()
	}
	body, status, err := get(ctx, u, map[string]string{"X-API-Key": s.Key, "Accept": "application/json"})
	if err != nil {
		return err
	}
	if status == http.StatusNotFound {
		return nil
	}
	if status != http.StatusOK {
		return httpErr("SubSource", status)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("SubSource: %w", err)
	}
	return nil
}

func (s *SubSource) Search(ctx context.Context, q Query, l lang.Language) ([]Candidate, error) {
	v := url.Values{"searchType": {"imdb"}, "imdb": {q.IMDbID}}
	if q.IsEpisode() {
		v.Set("season", strconv.Itoa(q.Season))
	}
	var found struct {
		Data []struct {
			MovieID int64 `json:"movieId"`
			Season  int   `json:"season"`
		} `json:"data"`
	}
	if err := s.call(ctx, "/movies/search", v, &found); err != nil {
		return nil, err
	}
	var movieID int64
	for _, d := range found.Data {
		if !q.IsEpisode() || d.Season == q.Season {
			movieID = d.MovieID
			break
		}
	}
	if movieID == 0 {
		return nil, nil
	}
	var subs struct {
		Data []struct {
			SubtitleID  int64    `json:"subtitleId"`
			Language    string   `json:"language"`
			ReleaseInfo []string `json:"releaseInfo"`
			HI          bool     `json:"hearingImpaired"`
			Foreign     bool     `json:"foreignParts"`
			Downloads   int      `json:"downloads"`
		} `json:"data"`
	}
	lv := url.Values{"movieId": {strconv.FormatInt(movieID, 10)}, "language": {strings.ToLower(l.Name)}, "limit": {"100"}, "sort": {"popular"}}
	if err := s.call(ctx, "/subtitles", lv, &subs); err != nil {
		return nil, err
	}
	var out []Candidate
	for _, d := range subs.Data {
		rel := strings.Join(d.ReleaseInfo, " / ")
		if !lang.Same(d.Language, l.Code1) {
			continue
		}
		// A season lists every episode: keep this one's.
		if q.IsEpisode() && !matchesEpisode(rel, q.Season, q.Episode) {
			continue
		}
		id := d.SubtitleID
		out = append(out, Candidate{Provider: s.Name(), ID: strconv.FormatInt(id, 10), Lang: l, Release: rel,
			HI: d.HI, Forced: d.Foreign, Downloads: d.Downloads,
			fetch: func(ctx context.Context) ([]byte, error) {
				data, status, err := get(ctx, s.base()+"/subtitles/"+strconv.FormatInt(id, 10)+"/download",
					map[string]string{"X-API-Key": s.Key})
				if err == nil && status != http.StatusOK {
					err = httpErr("SubSource download", status)
				}
				return data, err
			}})
	}
	return out, nil
}
