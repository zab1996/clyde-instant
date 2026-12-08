package tmdb

import (
	"context"
	"fmt"
	"net/url"
)

// Show is a TV series.
type Show struct {
	ID               int    `json:"id"`
	Name             string `json:"name"`
	OriginalName     string `json:"original_name"`
	OriginalLanguage string `json:"original_language"`
	Overview         string `json:"overview"`
	Tagline          string `json:"tagline"`
	FirstAirDate     string `json:"first_air_date"`
	PosterPath       string `json:"poster_path"`
	BackdropPath     string `json:"backdrop_path"`
	EpisodeRunTime   []int  `json:"episode_run_time"`
	Genres           []struct {
		Name string `json:"name"`
	} `json:"genres"`
	Networks []struct {
		Name string `json:"name"`
	} `json:"networks"`
	Seasons []struct {
		SeasonNumber int    `json:"season_number"`
		Name         string `json:"name"`
		EpisodeCount int    `json:"episode_count"`
		AirDate      string `json:"air_date"`
		PosterPath   string `json:"poster_path"`
		Overview     string `json:"overview"`
	} `json:"seasons"`
	ExternalIDs struct {
		IMDbID string `json:"imdb_id"`
		TVDBID int    `json:"tvdb_id"`
	} `json:"external_ids"`
}

func (s *Show) Year() int {
	if len(s.FirstAirDate) >= 4 {
		var y int
		fmt.Sscanf(s.FirstAirDate[:4], "%d", &y)
		return y
	}
	return 0
}

func (s *Show) GenreNames() []string {
	var out []string
	for _, g := range s.Genres {
		out = append(out, g.Name)
	}
	return out
}

// Runtime is the typical episode length in minutes (0 when unknown).
func (s *Show) Runtime() int {
	if len(s.EpisodeRunTime) > 0 {
		return s.EpisodeRunTime[0]
	}
	return 0
}

// Season is one season with its episodes.
type Season struct {
	SeasonNumber int    `json:"season_number"`
	Name         string `json:"name"`
	Overview     string `json:"overview"`
	AirDate      string `json:"air_date"`
	PosterPath   string `json:"poster_path"`
	Episodes     []struct {
		EpisodeNumber int    `json:"episode_number"`
		Name          string `json:"name"`
		Overview      string `json:"overview"`
		AirDate       string `json:"air_date"`
		Runtime       int    `json:"runtime"`
		StillPath     string `json:"still_path"`
	} `json:"episodes"`
}

// Show fetches a series with its season list and IMDb/TVDB ids.
func (c *Client) Show(ctx context.Context, id int) (*Show, error) {
	var s Show
	if err := c.get(ctx, fmt.Sprintf("/tv/%d", id), url.Values{"append_to_response": {"external_ids"}}, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// Season fetches one season's episodes.
func (c *Client) Season(ctx context.Context, showID, season int) (*Season, error) {
	var s Season
	if err := c.get(ctx, fmt.Sprintf("/tv/%d/season/%d", showID, season), nil, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// tvIDs fetches a TMDB list endpoint and returns the series ids on page 1.
func (c *Client) tvIDs(ctx context.Context, path string, q url.Values) ([]int, error) {
	var page struct {
		Results []struct {
			ID    int    `json:"id"`
			Adult bool   `json:"adult"`
			Type  string `json:"media_type"`
		} `json:"results"`
	}
	if err := c.get(ctx, path, q, &page); err != nil {
		return nil, err
	}
	var ids []int
	for _, r := range page.Results {
		if !r.Adult && (r.Type == "" || r.Type == "tv") {
			ids = append(ids, r.ID)
		}
	}
	return ids, nil
}

// TrendingTV is TMDB's weekly trending series.
func (c *Client) TrendingTV(ctx context.Context) ([]int, error) {
	return c.tvIDs(ctx, "/trending/tv/week", nil)
}

// PopularTV is TMDB's popular series.
func (c *Client) PopularTV(ctx context.Context) ([]int, error) {
	return c.tvIDs(ctx, "/tv/popular", nil)
}

// SearchTV finds series by name.
func (c *Client) SearchTV(ctx context.Context, query string) ([]int, error) {
	return c.tvIDs(ctx, "/search/tv", url.Values{"query": {query}, "include_adult": {"false"}})
}

// FindIMDbTV maps an IMDb id to a TMDB series id (0 when unknown).
func (c *Client) FindIMDbTV(ctx context.Context, imdbID string) (int, error) {
	var found struct {
		TV []struct {
			ID int `json:"id"`
		} `json:"tv_results"`
	}
	if err := c.get(ctx, "/find/"+url.PathEscape(imdbID), url.Values{"external_source": {"imdb_id"}}, &found); err != nil {
		return 0, err
	}
	if len(found.TV) == 0 {
		return 0, nil
	}
	return found.TV[0].ID, nil
}
