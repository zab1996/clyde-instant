// Package sources are content sources (cli_debrid's term) that put titles
// on Clyde Instant's "My List": watchlists and lists, as TMDB movie ids.
package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/redact"
)

const discover = "https://discover.provider.plex.tv"

// PlexWatchlist reads a Plex account's watchlist.
type PlexWatchlist struct {
	Token    string // a token for the account (Clyde Instant's server token works)
	ClientID string
	HTTP     *http.Client

	mu   sync.Mutex
	tmdb map[string]int // Plex ratingKey -> TMDB id (0: none)
}

func NewPlexWatchlist(token, clientID string) *PlexWatchlist {
	return &PlexWatchlist{Token: token, ClientID: clientID, HTTP: &http.Client{Timeout: 20 * time.Second}, tmdb: map[string]int{}}
}

func (p *PlexWatchlist) Name() string { return "Plex watchlist" }

type plexItem struct {
	RatingKey string `json:"ratingKey"`
	Type      string `json:"type"`
	Title     string `json:"title"`
	Guid      guids  `json:"Guid"`
}

// guids is Plex's "Guid" list (tmdb://, imdb://, tvdb://). The answer also
// has a "guid" string (plex://...), and Go matches JSON names without regard
// to case, so both land here: the string is ignored, the list kept.
type guids []struct {
	ID string `json:"id"`
}

func (g *guids) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return nil // the plex:// guid string
	}
	var list []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return err
	}
	*g = list
	return nil
}

func (p *PlexWatchlist) get(ctx context.Context, path string, q url.Values, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discover+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Token", p.Token)
	req.Header.Set("X-Plex-Client-Identifier", p.ClientID)
	resp, err := p.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("plex discover %s: %w", path, redact.Err(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("plex discover %s: HTTP %d", path, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

func tmdbFromGuids(item plexItem) int {
	for _, g := range item.Guid {
		if id, ok := strings.CutPrefix(g.ID, "tmdb://"); ok {
			n, _ := strconv.Atoi(id)
			return n
		}
	}
	return 0
}

// Movies returns the watchlist's movies as TMDB ids, newest first.
func (p *PlexWatchlist) Movies(ctx context.Context) ([]int, error) {
	movies, _, err := p.Items(ctx)
	return movies, err
}

// Items returns the watchlist's movies and shows as TMDB ids, newest first.
func (p *PlexWatchlist) Items(ctx context.Context) (movies, shows []int, err error) {
	for start := 0; ; start += 100 {
		var page struct {
			MediaContainer struct {
				TotalSize int        `json:"totalSize"`
				Metadata  []plexItem `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		q := url.Values{"includeGuids": {"1"}, "X-Plex-Container-Start": {strconv.Itoa(start)}, "X-Plex-Container-Size": {"100"}}
		if err := p.get(ctx, "/library/sections/watchlist/all", q, &page); err != nil {
			return nil, nil, err
		}
		for _, it := range page.MediaContainer.Metadata {
			if it.Type != "movie" && it.Type != "show" {
				continue
			}
			if id := p.tmdbID(ctx, it); id != 0 {
				if it.Type == "movie" {
					movies = append(movies, id)
				} else {
					shows = append(shows, id)
				}
			}
		}
		if len(page.MediaContainer.Metadata) == 0 || start+100 >= page.MediaContainer.TotalSize {
			return movies, shows, nil
		}
	}
}

// tmdbID maps a watchlist item to TMDB, asking Plex for the item's GUIDs
// when the list did not include them. Answers are cached.
func (p *PlexWatchlist) tmdbID(ctx context.Context, it plexItem) int {
	if id := tmdbFromGuids(it); id != 0 {
		return id
	}
	p.mu.Lock()
	id, ok := p.tmdb[it.RatingKey]
	p.mu.Unlock()
	if ok {
		return id
	}
	var meta struct {
		MediaContainer struct {
			Metadata []plexItem `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if err := p.get(ctx, "/library/metadata/"+url.PathEscape(it.RatingKey), url.Values{"includeGuids": {"1"}}, &meta); err != nil {
		return 0 // not cached: try again next refresh
	}
	if len(meta.MediaContainer.Metadata) > 0 {
		id = tmdbFromGuids(meta.MediaContainer.Metadata[0])
	}
	p.mu.Lock()
	p.tmdb[it.RatingKey] = id
	p.mu.Unlock()
	return id
}
