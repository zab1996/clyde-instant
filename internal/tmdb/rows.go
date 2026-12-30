package tmdb

import (
	"context"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"time"
)

// IDs lists TMDB ids from a list endpoint ("/movie/top_rated",
// "/discover/tv"...): movies or series, page 1 (20 titles).
func (c *Client) IDs(ctx context.Context, tv bool, path string, q url.Values) ([]int, error) {
	if tv {
		return c.tvIDs(ctx, path, q)
	}
	return c.listIDs(ctx, path, q)
}

// ListItems is a public TMDB list (v3 /list/{id}): its movies and series.
func (c *Client) ListItems(ctx context.Context, id string) (movies, shows []int, err error) {
	var list struct {
		Items []struct {
			ID    int    `json:"id"`
			Type  string `json:"media_type"`
			Adult bool   `json:"adult"`
		} `json:"items"`
	}
	if err := c.get(ctx, "/list/"+url.PathEscape(id), nil, &list); err != nil {
		return nil, nil, err
	}
	for _, it := range list.Items {
		switch {
		case it.Adult:
		case it.Type == "tv":
			shows = append(shows, it.ID)
		default:
			movies = append(movies, it.ID)
		}
	}
	return movies, shows, nil
}

// Named is an id with a name (a genre, a streaming service), or a code with
// one (a language, a country).
type Named struct {
	ID   int
	Code string
	Name string
}

// nameCache keeps the genre and service lists for a day.
type nameCache struct {
	mu sync.Mutex
	m  map[string]namedEntry
}

type namedEntry struct {
	list []Named
	at   time.Time
}

func (c *Client) named(ctx context.Context, key string, fetch func() ([]Named, error)) ([]Named, error) {
	c.names.mu.Lock()
	e, ok := c.names.m[key]
	c.names.mu.Unlock()
	if ok && time.Since(e.at) < 24*time.Hour {
		return e.list, nil
	}
	list, err := fetch()
	if err != nil {
		return nil, err
	}
	c.names.mu.Lock()
	if c.names.m == nil {
		c.names.m = map[string]namedEntry{}
	}
	c.names.m[key] = namedEntry{list, time.Now()}
	c.names.mu.Unlock()
	return list, nil
}

// Genres lists TMDB's movie or TV genres.
func (c *Client) Genres(ctx context.Context, tv bool) ([]Named, error) {
	media := map[bool]string{true: "tv", false: "movie"}[tv]
	return c.named(ctx, "genres/"+media, func() ([]Named, error) {
		var res struct {
			Genres []struct {
				ID   int    `json:"id"`
				Name string `json:"name"`
			} `json:"genres"`
		}
		if err := c.get(ctx, "/genre/"+media+"/list", nil, &res); err != nil {
			return nil, err
		}
		var out []Named
		for _, g := range res.Genres {
			out = append(out, Named{ID: g.ID, Name: g.Name})
		}
		return out, nil
	})
}

// Providers lists the streaming services TMDB knows in a region, most
// prominent first.
func (c *Client) Providers(ctx context.Context, tv bool, region string) ([]Named, error) {
	media := map[bool]string{true: "tv", false: "movie"}[tv]
	return c.named(ctx, "providers/"+media+"/"+region, func() ([]Named, error) {
		var res struct {
			Results []struct {
				ID       int            `json:"provider_id"`
				Name     string         `json:"provider_name"`
				Priority map[string]int `json:"display_priorities"`
			} `json:"results"`
		}
		if err := c.get(ctx, "/watch/providers/"+media, url.Values{"watch_region": {region}}, &res); err != nil {
			return nil, err
		}
		sort.SliceStable(res.Results, func(i, j int) bool {
			return res.Results[i].Priority[region] < res.Results[j].Priority[region]
		})
		var out []Named
		for _, p := range res.Results {
			out = append(out, Named{ID: p.ID, Name: p.Name})
		}
		return out, nil
	})
}

// Languages lists the languages a title can be from, by English name.
func (c *Client) Languages(ctx context.Context) ([]Named, error) {
	return c.coded(ctx, "/configuration/languages")
}

// Countries lists the countries a title can be from, by English name.
func (c *Client) Countries(ctx context.Context) ([]Named, error) {
	return c.coded(ctx, "/configuration/countries")
}

func (c *Client) coded(ctx context.Context, path string) ([]Named, error) {
	return c.named(ctx, path, func() ([]Named, error) {
		var res []struct {
			Language string `json:"iso_639_1"`
			Country  string `json:"iso_3166_1"`
			Name     string `json:"english_name"`
		}
		if err := c.get(ctx, path, nil, &res); err != nil {
			return nil, err
		}
		var out []Named
		for _, x := range res {
			if x.Name != "" && x.Language != "xx" { // xx: no language
				out = append(out, Named{Code: x.Language + x.Country, Name: x.Name})
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		return out, nil
	})
}

// Discover builds a /discover query.
type Discover struct {
	TV                bool
	Genre, Provider   int
	Region            string
	YearFrom, YearTo  int
	Sort              string // popular, rating, newest
	MinVotes          int
	Language          string // original language (ko)
	Country           string // country of origin (KR)
	DigitalSince      string // movies: released to stream/buy on or after this date
	OnlyReleasedUntil string // movies: released on or before this date
	// Until caps the date sorted on (movies' first release, series' first
	// air date), so "newest" starts at what is out rather than next year's.
	Until string
}

func (d Discover) Values() url.Values {
	q := url.Values{"include_adult": {"false"}, "page": {"1"}}
	sortBy := map[string]string{"rating": "vote_average.desc", "newest": "primary_release_date.desc"}[d.Sort]
	if sortBy == "" {
		sortBy = "popularity.desc"
	}
	dateField := "primary_release_date"
	if d.TV {
		dateField = "first_air_date"
		if d.Sort == "newest" {
			sortBy = "first_air_date.desc"
		}
	}
	q.Set("sort_by", sortBy)
	if d.Genre > 0 {
		q.Set("with_genres", strconv.Itoa(d.Genre))
	}
	if d.Provider > 0 && d.Region != "" {
		q.Set("with_watch_providers", strconv.Itoa(d.Provider))
		q.Set("watch_region", d.Region)
		q.Set("with_watch_monetization_types", "flatrate|free|ads")
	}
	if d.Language != "" {
		q.Set("with_original_language", d.Language)
	}
	if d.Country != "" {
		q.Set("with_origin_country", d.Country)
	}
	if d.YearFrom > 0 {
		q.Set(dateField+".gte", strconv.Itoa(d.YearFrom)+"-01-01")
	}
	if d.YearTo > 0 {
		q.Set(dateField+".lte", strconv.Itoa(d.YearTo)+"-12-31")
	}
	if d.Until != "" && (d.YearTo == 0 || d.Until < q.Get(dateField+".lte")) {
		q.Set(dateField+".lte", d.Until)
	}
	minVotes := d.MinVotes
	if d.Sort == "rating" && minVotes == 0 {
		minVotes = 300 // a 10/10 with three votes is not a top title
	}
	if d.Sort == "newest" && minVotes == 0 {
		minVotes = 30 // the newest titles are mostly ones no one has released
	}
	if minVotes > 0 {
		q.Set("vote_count.gte", strconv.Itoa(minVotes))
	}
	if d.DigitalSince != "" {
		q.Set("with_release_type", "4|5")
		q.Set("release_date.gte", d.DigitalSince)
	}
	if d.OnlyReleasedUntil != "" {
		q.Set("release_date.lte", d.OnlyReleasedUntil)
	}
	return q
}

// DiscoverIDs runs a /discover query.
func (c *Client) DiscoverIDs(ctx context.Context, d Discover) ([]int, error) {
	path := "/discover/movie"
	if d.TV {
		path = "/discover/tv"
	}
	return c.IDs(ctx, d.TV, path, d.Values())
}
