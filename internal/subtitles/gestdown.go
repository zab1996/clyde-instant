package subtitles

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Gestdown (api.gestdown.info) serves Addic7ed's TV subtitles without its
// captcha. TV only; shows are found by TVDB id, else by name.
type Gestdown struct {
	Base string // default https://api.gestdown.info
}

func (g *Gestdown) Name() string { return "Gestdown" }

func (g *Gestdown) base() string {
	if g.Base != "" {
		return g.Base
	}
	return "https://api.gestdown.info"
}

// gestdownLang is the ISO 639-3 code Gestdown takes (fra, deu: the
// terminology codes, not 639-2/B).
func gestdownLang(l Lang) string {
	for t, b := range alt2 {
		if b == l.Code2 && len(t) == 3 && t != "nob" && t != "nno" {
			return t
		}
	}
	return l.Code2
}

func (g *Gestdown) Search(ctx context.Context, q Query, lang Lang) ([]Candidate, error) {
	if !q.IsEpisode() {
		return nil, nil
	}
	hdr := map[string]string{"Accept": "application/json"}
	var shows struct {
		Shows []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"shows"`
	}
	path := "/shows/search/" + url.PathEscape(q.Title)
	if q.TVDBID > 0 {
		path = "/shows/external/tvdb/" + strconv.Itoa(q.TVDBID)
	}
	body, status, err := get(ctx, g.base()+path, hdr)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, httpErr("Gestdown", status)
	}
	if err := json.Unmarshal(body, &shows); err != nil {
		return nil, fmt.Errorf("Gestdown: %w", err)
	}
	showID := ""
	for _, s := range shows.Shows {
		if q.TVDBID > 0 || strings.EqualFold(s.Name, q.Title) {
			showID = s.ID
			break
		}
	}
	if showID == "" {
		return nil, nil
	}
	body, status, err = get(ctx, fmt.Sprintf("%s/subtitles/get/%s/%d/%d/%s", g.base(), url.PathEscape(showID), q.Season, q.Episode, gestdownLang(lang)), hdr)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, httpErr("Gestdown", status)
	}
	var res struct {
		Subs []struct {
			ID          string `json:"subtitleId"`
			Version     string `json:"version"`
			Completed   bool   `json:"completed"`
			HI          bool   `json:"hearingImpaired"`
			DownloadURI string `json:"downloadUri"`
			Downloads   int    `json:"downloadCount"`
		} `json:"matchingSubtitles"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("Gestdown: %w", err)
	}
	var out []Candidate
	for _, s := range res.Subs {
		if !s.Completed || s.DownloadURI == "" {
			continue
		}
		link := g.base() + s.DownloadURI
		out = append(out, Candidate{Provider: g.Name(), ID: s.ID, Lang: lang, Release: s.Version, HI: s.HI, Downloads: s.Downloads,
			fetch: func(ctx context.Context) ([]byte, error) {
				data, status, err := get(ctx, link, nil)
				if err == nil && status != http.StatusOK {
					err = httpErr("Gestdown download", status)
				}
				return data, err
			}})
	}
	return out, nil
}
