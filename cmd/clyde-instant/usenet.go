package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/budget"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/newznab"
	"github.com/zab1996/clyde-instant/internal/resolve"
	"github.com/zab1996/clyde-instant/internal/scrape"
	"github.com/zab1996/clyde-instant/internal/usenet"
)

// articleCacheBytes is the in-memory article cache shared by all streams.
const articleCacheBytes = 256 << 20

// openTimeout bounds opening one Usenet release: NZB download, first
// articles, archive headers and the health check.
const openTimeout = 45 * time.Second

// usenetSource is the resolver's view of Usenet: Newznab search, then
// NZB → seekable media served on a loopback URL.
type usenetSource struct {
	cfg  *config.Store
	pool *usenet.Pool
	srv  *usenet.Server

	// seasons caches each indexer's season-pack search, which is the same
	// for every episode of the season: a binge asks it once, not per episode.
	smu     sync.Mutex
	seasons map[string]seasonHit
}

type seasonHit struct {
	rs       []newznab.Result
	complete bool // holds every result: an episode search adds nothing
	at       time.Time
}

const seasonTTL = 6 * time.Hour

func seasonKey(ix config.Indexer, m resolve.Movie) string {
	return fmt.Sprintf("%s|%s|%d|%d", ix.ID, m.IMDbID, m.TVDBID, m.Season)
}

func (u *usenetSource) seasonSearch(ctx context.Context, ix config.Indexer, m resolve.Movie) ([]newznab.Result, error) {
	if h, ok := u.knownSeason(ix, m); ok {
		return h.rs, nil
	}
	rs, complete, err := newznab.Season(ctx, ix, m.IMDbID, m.TVDBID, m.Season)
	if err != nil {
		return nil, err
	}
	u.smu.Lock()
	if len(u.seasons) > 500 {
		u.seasons = map[string]seasonHit{}
	}
	u.seasons[seasonKey(ix, m)] = seasonHit{rs, complete, time.Now()}
	u.smu.Unlock()
	return rs, nil
}

// knownSeason is the season's search when it is still fresh.
func (u *usenetSource) knownSeason(ix config.Indexer, m resolve.Movie) (seasonHit, bool) {
	u.smu.Lock()
	defer u.smu.Unlock()
	h, ok := u.seasons[seasonKey(ix, m)]
	return h, ok && time.Since(h.at) < seasonTTL
}

func newUsenetSource(ctx context.Context, cfg *config.Store) (*usenetSource, error) {
	srv, err := usenet.NewServer()
	if err != nil {
		return nil, err
	}
	u := &usenetSource{cfg: cfg, pool: usenet.NewPool(articleCacheBytes), srv: srv, seasons: map[string]seasonHit{}}
	// Never a reason not to start: the settings page is where it gets fixed.
	if err := u.pool.Configure(ctx, cfg.Get().Usenet, cfg.Get().UsenetMode); err != nil {
		slog.Warn("usenet providers", "err", err)
	}
	st := cfg.Get().Storage
	if err := u.pool.ConfigureCache(st.CacheDir, st.CacheMaxGB); err != nil {
		slog.Warn("usenet disk cache", "err", err)
	}
	cfg.OnChange(func(old, cur config.Config) {
		if old.Storage.CacheDir != cur.Storage.CacheDir || old.Storage.CacheMaxGB != cur.Storage.CacheMaxGB {
			if err := u.pool.ConfigureCache(cur.Storage.CacheDir, cur.Storage.CacheMaxGB); err != nil {
				slog.Warn("usenet disk cache", "err", err)
			}
		}
		if !slices.Equal(old.Usenet, cur.Usenet) || old.UsenetMode != cur.UsenetMode {
			if err := u.pool.Configure(ctx, cur.Usenet, cur.UsenetMode); err != nil {
				slog.Warn("usenet providers", "err", err)
			}
		}
	})
	return u, nil
}

func (u *usenetSource) indexers() []config.Indexer {
	var out []config.Indexer
	for _, ix := range u.cfg.Get().Indexers {
		if ix.Enabled {
			out = append(out, ix)
		}
	}
	return out
}

func (u *usenetSource) Ready() bool { return u.pool.Ready() && len(u.indexers()) > 0 }

// Search asks every enabled indexer at once (an episode: the episode and
// its season, for packs) and hands each answer to found as it comes, so one
// slow indexer does not hold back the others'; it fails only when every
// search does.
func (u *usenetSource) Search(ctx context.Context, m resolve.Movie, found func([]scrape.Result)) error {
	type query func(config.Indexer) ([]newznab.Result, error)
	var queries []query
	if m.IsEpisode() {
		queries = []query{
			func(ix config.Indexer) ([]newznab.Result, error) {
				if h, ok := u.knownSeason(ix, m); ok && h.complete {
					return nil, nil // the season's answer has every episode's
				}
				return newznab.Episode(ctx, ix, m.IMDbID, m.TVDBID, m.Season, m.Episode)
			},
			func(ix config.Indexer) ([]newznab.Result, error) {
				return u.seasonSearch(ctx, ix, m)
			},
		}
		if m.Anime && m.Absolute > 0 {
			// Anime is posted with absolute numbers, which id searches
			// often miss: "Dragon Ball 001".
			q := fmt.Sprintf("%s %02d", m.Title, m.Absolute)
			if total(m.SeasonCounts) > 99 {
				q = fmt.Sprintf("%s %03d", m.Title, m.Absolute)
			}
			queries = append(queries, func(ix config.Indexer) ([]newznab.Result, error) {
				return newznab.Search(ctx, ix, q)
			})
		}
	} else {
		queries = []query{func(ix config.Indexer) ([]newznab.Result, error) { return newznab.Movie(ctx, ix, m.IMDbID) }}
	}
	ixs := u.indexers()
	var mu sync.Mutex
	gotSome := false
	seen := map[string]bool{}
	var errs []error
	var wg sync.WaitGroup
	for _, ix := range ixs {
		for _, q := range queries {
			wg.Add(1)
			go func(ix config.Indexer, q query) {
				defer wg.Done()
				rs, err := q(ix)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					errs = append(errs, err)
					return
				}
				var out []scrape.Result
				for _, r := range rs {
					if seen[r.Indexer+"|"+r.Title] {
						continue
					}
					seen[r.Indexer+"|"+r.Title] = true
					out = append(out, scrape.Result{Title: r.Title, SizeGB: math.Round(float64(r.Size)/(1<<30)*100) / 100,
						Source: r.Indexer, Indexer: r.Indexer, NZBURL: r.NZBURL})
				}
				if len(out) > 0 {
					gotSome = true
					found(out) // under mu: answers are handed over one at a time
				}
			}(ix, q)
		}
	}
	wg.Wait()
	if !gotSome && len(errs) == len(ixs)*len(queries) && len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

func total(counts map[int]int) int {
	n := 0
	for s, c := range counts {
		if s > 0 {
			n += c
		}
	}
	return n
}

// Open downloads the NZB, finds the video, checks it really downloads and
// serves it.
func (u *usenetSource) Open(ctx context.Context, res scrape.Result) (*resolve.Resolution, error) {
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	nzb, err := newznab.NZB(ctx, newznab.Result{Title: res.Title, NZBURL: res.NZBURL, Indexer: res.Indexer})
	if err != nil {
		return nil, err
	}
	m, err := usenet.Open(ctx, u.pool, nzb, usenet.Target{Season: res.Season, Episode: res.Episode, Absolute: res.Absolute})
	if err != nil {
		return nil, err
	}
	if err := m.Check(ctx); err != nil {
		return nil, fmt.Errorf("health check: %w", err)
	}
	return &resolve.Resolution{URL: u.srv.Add(m), Filename: m.Name, Size: m.Size, Provider: "usenet"}, nil
}

// indexerRule is an indexer's allowance: one request a second, ten back to
// back (a play's searches and the NZBs it tries), and its daily limit when
// one is set.
//
// NZBgeek blocks an address for 30 minutes after a fast burst: measured
// 2026-12-30, the eleventh request in 3.5 seconds got a 429. Its three back to
// back are the most searches one play starts with.
func indexerRule(host string, daily int) budget.Rule {
	host = strings.ToLower(host)
	if host == "nzbgeek.info" || strings.HasSuffix(host, ".nzbgeek.info") {
		return budget.Rule{PerSecond: 1.0 / 3, Burst: 3, Daily: daily, DownloadsFirst: true}
	}
	return budget.Rule{PerSecond: 1, Burst: 10, Daily: daily}
}

// registerIndexers puts every indexer under the request budget. One whose
// key or address changed since old is asked again at once, not after the pause
// the old key earned it.
func registerIndexers(old, ixs []config.Indexer) {
	was := map[string]config.Indexer{}
	for _, ix := range old {
		was[ix.ID] = ix
	}
	for _, ix := range ixs {
		u, err := url.Parse(ix.URL)
		if err != nil || u.Host == "" {
			continue
		}
		// host:port: local indexer managers share an address with scrapers.
		s := budget.Default.Register(newznab.ServiceName(ix), indexerRule(u.Hostname(), ix.DailyLimit), u.Host)
		if o, ok := was[ix.ID]; ok && (o.APIKey != ix.APIKey || o.URL != ix.URL) {
			s.Resume()
		}
	}
}
