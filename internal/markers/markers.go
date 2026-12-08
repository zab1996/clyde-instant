// Package markers finds Skip Intro and Skip Credits ranges for a release:
// named chapters in the file first, then TheIntroDB (crowd-sourced times
// keyed by TMDB id and runtime). Lookups are cached; nothing is submitted.
package markers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// Marker is one skip range, as PMS reports it.
type Marker struct {
	Type           string // intro, credits
	StartMs, EndMs int64
	Final          bool // credits that run to the end of the file
	Source         string
}

const (
	defaultBase = "https://api.theintrodb.org/v4"
	hitTTL      = 7 * 24 * time.Hour
	missTTL     = 24 * time.Hour
	// maxCutDiff is how far (as a fraction) a release's runtime may be from
	// the one TheIntroDB timed before its times are not trusted: past that
	// it is probably a different cut.
	maxCutDiff = 0.05
	// endSlack: credits ending this close to the end run to the end.
	endSlack = 2 * time.Second
	// minConfidence drops TheIntroDB ranges few people agree on (a single
	// submission is often 0.1): a wrong skip is worse than none.
	minConfidence = 0.2
)

type Service struct {
	BaseURL string
	HTTP    *http.Client

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	ranges []Marker
	refMs  int64
	until  time.Time
}

func New() *Service {
	return &Service{BaseURL: defaultBase, HTTP: &http.Client{Timeout: 5 * time.Second}, cache: map[string]cached{}}
}

// For returns the markers for a probed movie, sorted by start; empty when
// nothing is known.
func (s *Service) For(ctx context.Context, tmdbID int, info *catalog.MediaInfo) []Marker {
	return s.ForEpisode(ctx, tmdbID, 0, 0, info)
}

// ForEpisode is For with a season and episode (0, 0 for a movie); tmdbID
// is then the show's.
func (s *Service) ForEpisode(ctx context.Context, tmdbID, season, episode int, info *catalog.MediaInfo) []Marker {
	if info == nil || info.Placeholder || info.DurationMs <= 0 {
		return nil
	}
	out := FromChapters(info)
	have := map[string]bool{}
	for _, m := range out {
		have[m.Type] = true
	}
	if tmdbID > 0 && (!have["intro"] || !have["credits"]) {
		for _, m := range s.remote(ctx, tmdbID, season, episode, info.DurationMs) {
			if !have[m.Type] {
				out = append(out, m)
			}
		}
	}
	return finish(out, info.DurationMs)
}

// FromChapters uses explicitly named chapters only; "Chapter 05" says
// nothing about what it holds.
func FromChapters(info *catalog.MediaInfo) []Marker {
	var out []Marker
	for _, c := range info.Chapters {
		kind := ""
		switch strings.ToLower(strings.TrimSpace(c.Title)) {
		case "intro", "opening", "opening credits", "opening titles", "op":
			kind = "intro"
		case "credits", "end credits", "closing credits", "ending", "ed", "end titles":
			kind = "credits"
		}
		if kind != "" {
			out = append(out, Marker{Type: kind, StartMs: c.StartMs, EndMs: c.EndMs, Source: "chapter"})
		}
	}
	return out
}

// finish drops invalid ranges, snaps credits that end at the end of the
// file to it and marks the last such one final, as PMS does.
func finish(ms []Marker, durMs int64) []Marker {
	var out []Marker
	for _, m := range ms {
		if m.Type == "credits" && m.EndMs >= durMs-endSlack.Milliseconds() {
			m.EndMs = durMs
		}
		if m.StartMs < 0 || m.EndMs <= m.StartMs || m.EndMs > durMs {
			continue
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartMs < out[j].StartMs })
	last := -1
	for i, m := range out {
		if m.Type == "credits" {
			last = i
		}
	}
	if last >= 0 && out[last].EndMs == durMs {
		out[last].Final = true
	}
	return out
}

// remote asks TheIntroDB and moves its times onto this release: intro as
// timed, credits by the runtime difference (they are anchored to the end).
func (s *Service) remote(ctx context.Context, tmdbID, season, episode int, durMs int64) []Marker {
	// Releases of one cut differ by seconds; cache per 10 s of runtime.
	key := fmt.Sprintf("%d|%d|%d|%d", tmdbID, season, episode, durMs/10000)
	s.mu.Lock()
	c, ok := s.cache[key]
	s.mu.Unlock()
	if !ok || time.Now().After(c.until) {
		ranges, ref, err := s.fetch(ctx, tmdbID, season, episode, durMs)
		if err != nil {
			slog.Debug("theintrodb lookup failed", "tmdb", tmdbID, "err", err)
			return nil
		}
		ttl := hitTTL
		if len(ranges) == 0 {
			ttl = missTTL
		}
		c = cached{ranges: ranges, refMs: ref, until: time.Now().Add(ttl)}
		s.mu.Lock()
		s.cache[key] = c
		s.mu.Unlock()
	}
	if c.refMs <= 0 || len(c.ranges) == 0 {
		return nil
	}
	diff := durMs - c.refMs
	if float64(abs(diff)) > maxCutDiff*float64(c.refMs) {
		return nil
	}
	var out []Marker
	for _, m := range c.ranges {
		if m.Type == "credits" {
			m.StartMs += diff
			m.EndMs += diff
		}
		out = append(out, m)
	}
	return out
}

func abs(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

func (s *Service) fetch(ctx context.Context, tmdbID, season, episode int, durMs int64) ([]Marker, int64, error) {
	q := url.Values{"tmdb_id": {strconv.Itoa(tmdbID)}, "duration_ms": {strconv.FormatInt(durMs, 10)},
		"merge_unknown": {"false"}, "details": {"true"}}
	if season > 0 {
		q.Set("season", strconv.Itoa(season))
		q.Set("episode", strconv.Itoa(episode))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.BaseURL, "/")+"/media?"+q.Encode(), nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Clyde Instant")
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, durMs, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("theintrodb: HTTP %d", resp.StatusCode)
	}
	return parse(io.LimitReader(resp.Body, 1<<20), durMs)
}

// parse reads TheIntroDB's answer: {"group_duration_ms": n, "intro":
// [{"start_ms","end_ms"}], "credits": [...]}. A missing start means the
// start of the file, a missing end the end of the timed runtime.
func parse(r io.Reader, durMs int64) ([]Marker, int64, error) {
	var body map[string]json.RawMessage
	if err := json.NewDecoder(r).Decode(&body); err != nil {
		return nil, 0, err
	}
	ref := durMs
	for _, f := range []string{"group_duration_ms", "groupDurationMs"} {
		var ms *int64
		if raw := body[f]; len(raw) > 0 && json.Unmarshal(raw, &ms) == nil && ms != nil && *ms > 0 {
			ref = *ms
			break
		}
	}
	var out []Marker
	for _, kind := range []string{"intro", "credits"} {
		raw := body[kind]
		if len(raw) == 0 {
			continue
		}
		var ranges []struct {
			Start      *int64   `json:"start_ms"`
			End        *int64   `json:"end_ms"`
			Confidence *float64 `json:"confidence"`
		}
		if err := json.Unmarshal(raw, &ranges); err != nil {
			continue
		}
		for _, rg := range ranges {
			if rg.Confidence != nil && *rg.Confidence < minConfidence {
				continue
			}
			m := Marker{Type: kind, StartMs: 0, EndMs: ref, Source: "theintrodb"}
			if rg.Start != nil {
				m.StartMs = *rg.Start
			}
			if rg.End != nil {
				m.EndMs = *rg.End
			}
			out = append(out, m)
		}
	}
	return out, ref, nil
}
