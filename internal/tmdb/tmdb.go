// Package tmdb fetches the movie facts Clyde Instant's catalogue and ranker need.
package tmdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	apiBase   = "https://api.themoviedb.org/3"
	imageBase = "https://image.tmdb.org/t/p/"
)

type Client struct {
	Key  string
	HTTP *http.Client

	dir string // disk cache of title details ("" off)
}

func New(key string) *Client {
	return &Client{Key: key, HTTP: &http.Client{Timeout: 15 * time.Second}}
}

type Movie struct {
	ID               int    `json:"id"`
	IMDbID           string `json:"imdb_id"`
	Title            string `json:"title"`
	OriginalTitle    string `json:"original_title"`
	OriginalLanguage string `json:"original_language"`
	Overview         string `json:"overview"`
	Tagline          string `json:"tagline"`
	ReleaseDate      string `json:"release_date"`
	Runtime          int    `json:"runtime"`
	PosterPath       string `json:"poster_path"`
	BackdropPath     string `json:"backdrop_path"`
	Genres           []struct {
		Name string `json:"name"`
	} `json:"genres"`
	ProductionCompanies []struct {
		Name string `json:"name"`
	} `json:"production_companies"`
	OriginCountry []string `json:"origin_country"`
	ReleaseDates  struct {
		Results []struct {
			Country string `json:"iso_3166_1"`
			Dates   []struct {
				Date string `json:"release_date"`
				Type int    `json:"type"` // 1 premiere, 2 limited, 3 theatrical, 4 digital, 5 physical, 6 TV
			} `json:"release_dates"`
		} `json:"results"`
	} `json:"release_dates"`
}

// AvailableFrom is the day the film can be obtained: its earliest digital,
// physical or TV release (cli_debrid's rule for leaving Unreleased), else
// 120 days after the theatrical date. Empty when TMDB has no dates.
func (m *Movie) AvailableFrom() string {
	best := ""
	for _, c := range m.ReleaseDates.Results {
		for _, d := range c.Dates {
			if d.Type >= 4 && len(d.Date) >= 10 && (best == "" || d.Date[:10] < best) {
				best = d.Date[:10]
			}
		}
	}
	if best != "" {
		return best
	}
	if t, err := time.Parse("2006-01-02", m.ReleaseDate); err == nil {
		return t.AddDate(0, 0, 120).Format("2006-01-02")
	}
	return ""
}

func (m *Movie) Year() int {
	if len(m.ReleaseDate) >= 4 {
		var y int
		fmt.Sscanf(m.ReleaseDate[:4], "%d", &y)
		return y
	}
	return 0
}

func (m *Movie) GenreNames() []string {
	var out []string
	for _, g := range m.Genres {
		out = append(out, g.Name)
	}
	return out
}

func (c *Client) get(ctx context.Context, path string, q url.Values, v any) error {
	if q == nil {
		q = url.Values{}
	}
	file := c.cacheFile(path, q.Encode()) // before the key: it is not part of the question
	if b := c.cached(file, path); b != nil && json.Unmarshal(b, v) == nil {
		return nil
	}
	q.Set("api_key", c.Key)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		// The transport's error quotes the address, which holds the key.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("tmdb %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("tmdb %s: HTTP %d", path, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("tmdb %s: %w", path, err)
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("tmdb %s: %w", path, err)
	}
	c.store(file, body)
	return nil
}

// Movie fetches a movie's details by TMDB id.
func (c *Client) Movie(ctx context.Context, id int) (*Movie, error) {
	var m Movie
	if err := c.get(ctx, fmt.Sprintf("/movie/%d", id), url.Values{"append_to_response": {"release_dates"}}, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// Image downloads a poster or backdrop at the given size ("w500", "w1280").
func (c *Client) Image(ctx context.Context, path, size string) ([]byte, string, error) {
	if path == "" {
		return nil, "", fmt.Errorf("no image")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageBase+size+path, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("tmdb image: HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	return b, resp.Header.Get("Content-Type"), err
}

// listIDs fetches a TMDB list endpoint and returns the movie ids on page 1.
func (c *Client) listIDs(ctx context.Context, path string, q url.Values) ([]int, error) {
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
		if !r.Adult && (r.Type == "" || r.Type == "movie") {
			ids = append(ids, r.ID)
		}
	}
	return ids, nil
}

// Trending is TMDB's weekly trending movies.
func (c *Client) Trending(ctx context.Context) ([]int, error) {
	return c.listIDs(ctx, "/trending/movie/week", nil)
}

// Popular is TMDB's popular movies.
func (c *Client) Popular(ctx context.Context) ([]int, error) {
	return c.listIDs(ctx, "/movie/popular", nil)
}

// Search finds movies by title.
func (c *Client) Search(ctx context.Context, query string) ([]int, error) {
	return c.listIDs(ctx, "/search/movie", url.Values{"query": {query}, "include_adult": {"false"}})
}

// FindIMDb maps an IMDb id to a TMDB movie id (0 when unknown).
func (c *Client) FindIMDb(ctx context.Context, imdbID string) (int, error) {
	var found struct {
		Movies []struct {
			ID int `json:"id"`
		} `json:"movie_results"`
	}
	if err := c.get(ctx, "/find/"+url.PathEscape(imdbID), url.Values{"external_source": {"imdb_id"}}, &found); err != nil {
		return 0, err
	}
	if len(found.Movies) == 0 {
		return 0, nil
	}
	return found.Movies[0].ID, nil
}
