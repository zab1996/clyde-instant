package subtitles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/redact"

	"github.com/zab1996/clyde-instant/internal/lang"
)

// Query is the title being played.
type Query struct {
	IMDbID          string // the film's, or the show's for an episode
	TMDBID, TVDBID  int
	Title           string // the film's or the show's
	Year            int
	Season, Episode int
	Release         string // name of the release playing, for matching
	// AltSeason/AltEpisode is the same episode in TheTVDB's order, when TMDB
	// numbers it differently (anime split into cours: TMDB S01E15 is
	// S02E03 on TheTVDB and on the subtitle sites). AltFirst tries it first.
	AltSeason, AltEpisode int
	AltFirst              bool
}

// orders are the numberings to search with, in turn: the alternative one
// first when AltFirst, else TMDB's first.
func (q Query) orders() []Query {
	if !q.IsEpisode() || q.AltEpisode <= 0 || (q.AltSeason == q.Season && q.AltEpisode == q.Episode) {
		return []Query{q}
	}
	alt := q
	alt.Season, alt.Episode = q.AltSeason, q.AltEpisode
	alt.AltSeason, alt.AltEpisode, alt.AltFirst = 0, 0, false
	plain := q
	plain.AltSeason, plain.AltEpisode, plain.AltFirst = 0, 0, false
	if q.AltFirst {
		return []Query{alt, plain}
	}
	return []Query{plain, alt}
}

func (q Query) IsEpisode() bool { return q.Season > 0 || q.Episode > 0 }

// Candidate is one subtitle a provider offers.
type Candidate struct {
	Provider  string
	ID        string
	Lang      lang.Language
	Release   string // what the provider says it was made for
	HI        bool
	Forced    bool
	Downloads int
	Score     float64

	fetch func(ctx context.Context) ([]byte, error)
	// blocked reports that the provider will not hand out downloads for now
	// (out of downloads, or the account may not download): such a
	// subtitle is not offered to players. Nil: never blocked.
	blocked func() bool
}

// Download fetches the subtitle file (the Settings test uses it).
func (c Candidate) Download(ctx context.Context) ([]byte, error) { return c.fetch(ctx) }

// available reports whether the candidate can be downloaded now.
func (c Candidate) available() bool { return c.blocked == nil || !c.blocked() }

// Provider searches one subtitle site.
type Provider interface {
	Name() string
	Search(ctx context.Context, q Query, l lang.Language) ([]Candidate, error)
}

// errQuota marks a provider out of downloads until its reset.
var errQuota = errors.New("daily download limit reached")

// ErrVIPOnly is opensubtitles.org sending its "become VIP" notice in place of
// a subtitle: the account may not download through apps.
var ErrVIPOnly = fmt.Errorf("opensubtitles.org sent its 'become VIP' notice instead of a subtitle: it only gives subtitles to apps for VIP accounts (%w)", errQuota)

const userAgent = "Clyde Instant v0.1"

var client = &http.Client{Timeout: 20 * time.Second}

func get(ctx context.Context, url string, hdr map[string]string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", userAgent)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	return do(req)
}

func do(req *http.Request) ([]byte, int, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, redact.Err(err) // addresses can hold API keys
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFile))
	return body, resp.StatusCode, err
}

func httpErr(provider string, status int) error {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return fmt.Errorf("%s rejected the key", provider)
	}
	return fmt.Errorf("%s: HTTP %d", provider, status)
}

func imdbNumber(id string) string { return strings.TrimLeft(strings.TrimPrefix(id, "tt"), "0") }
