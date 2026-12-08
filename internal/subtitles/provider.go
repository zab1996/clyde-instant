package subtitles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Query is the title being played.
type Query struct {
	IMDbID          string // the film's, or the show's for an episode
	TMDBID, TVDBID  int
	Title           string // the film's or the show's
	Year            int
	Season, Episode int
	Release         string // name of the release playing, for matching
}

func (q Query) IsEpisode() bool { return q.Season > 0 || q.Episode > 0 }

// Candidate is one subtitle a provider offers.
type Candidate struct {
	Provider  string
	ID        string
	Lang      Lang
	Release   string // what the provider says it was made for
	HI        bool
	Forced    bool
	Downloads int
	Score     float64

	fetch func(ctx context.Context) ([]byte, error)
}

// Provider searches one subtitle site.
type Provider interface {
	Name() string
	Search(ctx context.Context, q Query, lang Lang) ([]Candidate, error)
}

// errQuota marks a provider out of downloads until its reset.
var errQuota = errors.New("daily download limit reached")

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
		return nil, 0, redact(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFile))
	return body, resp.StatusCode, err
}

// redact keeps URLs (which can hold API keys) out of errors.
func redact(err error) error {
	msg := err.Error()
	if i := strings.Index(msg, "http"); i >= 0 {
		if j := strings.IndexAny(msg[i:], " \""); j > 0 {
			msg = msg[:i] + "<url>" + msg[i+j:]
		} else {
			msg = msg[:i] + "<url>"
		}
	}
	return errors.New(msg)
}

func httpErr(provider string, status int) error {
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return fmt.Errorf("%s rejected the key", provider)
	}
	return fmt.Errorf("%s: HTTP %d", provider, status)
}

func imdbNumber(id string) string { return strings.TrimLeft(strings.TrimPrefix(id, "tt"), "0") }
