// Package tmdb fetches the movie facts Clyde Instant's catalogue and ranker need.
package tmdb

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zab1996/clyde-instant/internal/lru"
	"github.com/zab1996/clyde-instant/internal/redact"
)

const (
	apiBase   = "https://api.themoviedb.org/3"
	imageBase = "https://image.tmdb.org/t/p/"
)

// Client asks TMDB. It is safe for concurrent use.
type Client struct {
	HTTP *http.Client

	key    atomic.Value // string; changes from the settings page
	dir    string       // disk cache of title details ("" off)
	names  nameCache
	recent *lru.Cache[answer] // searches and lists, kept recentTTL
}

// recentTTL is how long a search or list answer is reused: Plex apps search
// as the viewer types, and ask again for every row they open.
const recentTTL = time.Hour

type answer struct {
	body []byte
	at   time.Time
}

func New(key string) *Client {
	c := &Client{HTTP: &http.Client{Timeout: 15 * time.Second}, recent: lru.New[answer](8 << 20)}
	c.SetKey(key)
	return c
}

// SetKey changes the API key.
func (c *Client) SetKey(key string) { c.key.Store(key) }

// yearOf is the year of a YYYY-MM-DD date, 0 when there is none.
func yearOf(date string) int {
	if len(date) < 4 {
		return 0
	}
	y, _ := strconv.Atoi(date[:4])
	return y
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
	Credits       Credits  `json:"credits"`
	ReleaseDates  struct {
		Results []struct {
			Country string `json:"iso_3166_1"`
			Dates   []struct {
				Certification string `json:"certification"`
				Date          string `json:"release_date"`
				Type          int    `json:"type"` // 1 premiere, 2 limited, 3 theatrical, 4 digital, 5 physical, 6 TV
			} `json:"release_dates"`
		} `json:"results"`
	} `json:"release_dates"`
}

// Certification is the film's US age rating ("PG-13"), the scale Plex's
// sharing limits use; empty when TMDB has none.
func (m *Movie) Certification() string {
	for _, c := range m.ReleaseDates.Results {
		if c.Country != "US" {
			continue
		}
		for _, d := range c.Dates {
			if d.Certification != "" {
				return d.Certification
			}
		}
	}
	return ""
}

// AvailableFrom is the day the film can be obtained, by Clyde's rules
// (metadata.get_release_date): its earliest digital, physical or TV release in
// any country. A lone such date within 3 days of the cinema release is a
// mistake in the data and is ignored. Without one, the film counts 120 days
// after its first cinema release (Clyde waits 180: here it only decides which
// rows show it), or two years after its premiere. Empty when
// TMDB has no dates.
func (m *Movie) AvailableFrom() string {
	var digital, theatrical, premiere []time.Time
	for _, c := range m.ReleaseDates.Results {
		for _, d := range c.Dates {
			t, err := time.Parse("2006-01-02", d.Date[:min(10, len(d.Date))])
			if err != nil {
				continue
			}
			switch d.Type {
			case 1:
				premiere = append(premiere, t)
			case 2, 3:
				theatrical = append(theatrical, t)
			case 4, 5, 6:
				digital = append(digital, t)
			}
		}
	}
	if len(digital) == 1 && len(theatrical) > 0 {
		slices.SortFunc(theatrical, time.Time.Compare)
		if gap := digital[0].Sub(theatrical[len(theatrical)/2]); gap.Abs() <= 3*24*time.Hour {
			digital = nil
		}
	}
	day := func(t time.Time) string { return t.Format("2006-01-02") }
	switch {
	case len(digital) > 0:
		return day(slices.MinFunc(digital, time.Time.Compare))
	case len(theatrical) > 0:
		return day(slices.MinFunc(theatrical, time.Time.Compare).AddDate(0, 0, 120))
	case len(premiere) > 0:
		return day(slices.MinFunc(premiere, time.Time.Compare).AddDate(2, 0, 0))
	}
	if t, err := time.Parse("2006-01-02", m.ReleaseDate); err == nil {
		return day(t.AddDate(0, 0, 120))
	}
	return ""
}

func (m *Movie) Year() int { return yearOf(m.ReleaseDate) }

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
	memo := ""
	if strings.HasPrefix(path, "/search/") || strings.HasPrefix(path, "/list/") {
		memo = path + "?" + q.Encode()
		if a, ok := c.recent.Get(memo); ok && time.Since(a.at) < recentTTL && json.Unmarshal(a.body, v) == nil {
			return nil
		}
	}
	key, _ := c.key.Load().(string)
	q.Set("api_key", key)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("tmdb %s: %w", path, redact.Err(err))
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
	if memo != "" {
		c.recent.Put(memo, answer{body, time.Now()}, int64(len(body)))
	}
	return nil
}

// Movie fetches a movie's details by TMDB id.
func (c *Client) Movie(ctx context.Context, id int) (*Movie, error) {
	var m Movie
	if err := c.get(ctx, fmt.Sprintf("/movie/%d", id), url.Values{"append_to_response": {"release_dates,credits"}}, &m); err != nil {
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

// Credits are a title's cast (in billing order) and crew.
type Credits struct {
	Cast []struct {
		Name        string `json:"name"`
		Character   string `json:"character"`
		ProfilePath string `json:"profile_path"`
	} `json:"cast"`
	Crew []struct {
		Name string `json:"name"`
		Job  string `json:"job"`
	} `json:"crew"`
}

// People lists the crew with one of jobs, each once, in TMDB's order.
func (c Credits) People(jobs ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range c.Crew {
		for _, j := range jobs {
			if p.Job == j && !seen[p.Name] {
				seen[p.Name] = true
				out = append(out, p.Name)
			}
		}
	}
	return out
}
