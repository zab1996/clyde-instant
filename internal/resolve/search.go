package resolve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/scrape"
)

// Searching: every scraper and indexer at once, and the cache of their answers.

// searchTTL is how long found releases are reused; emptyTTL how long
// "nothing found" (or every source failing) is, so a title with no
// releases does not search again each time it is opened.
const (
	searchTTL   = 6 * time.Hour
	emptyTTL    = 30 * time.Minute
	failedTTL   = 5 * time.Minute // a source failed: try it again soon
	maxSearches = 2000
)

type searchEntry struct {
	torrents, nzbs []scrape.Result
	err            error
	partial        bool // one source failed, the other answered
	at             time.Time
}

func (e searchEntry) fresh(now time.Time) bool {
	ttl := searchTTL
	switch {
	case e.err != nil || e.partial:
		ttl = failedTTL
	case len(e.torrents) == 0 && len(e.nzbs) == 0:
		ttl = emptyTTL
	}
	return now.Sub(e.at) < ttl
}

func searchKey(m Movie) string { return fmt.Sprintf("%s|%d|%d", m.IMDbID, m.Season, m.Episode) }

// cachedSearch answers from the search cache, else searches once.
func (r *Resolver) cachedSearch(ctx context.Context, m Movie) (torrents, nzbs []scrape.Result, err error) {
	k, now := searchKey(m), time.Now()
	r.smu.Lock()
	if e, ok := r.searches[k]; ok && e.fresh(now) {
		r.smu.Unlock()
		return clone(e.torrents), clone(e.nzbs), e.err
	}
	r.smu.Unlock()
	var partial bool
	torrents, nzbs, partial, err = r.search(ctx, m)
	if ctx.Err() != nil {
		return torrents, nzbs, err // cancelled: says nothing about the title
	}
	r.smu.Lock()
	if r.searches == nil {
		r.searches = map[string]searchEntry{}
	}
	if len(r.searches) >= maxSearches {
		for key, e := range r.searches {
			if !e.fresh(now) {
				delete(r.searches, key)
			}
		}
		for key := range r.searches { // still full: drop any
			if len(r.searches) < maxSearches {
				break
			}
			delete(r.searches, key)
		}
	}
	r.searches[k] = searchEntry{clone(torrents), clone(nzbs), err, partial, now}
	r.smu.Unlock()
	return torrents, nzbs, err
}

// ForgetSearches drops every cached search: results carry the name their
// scraper or indexer had, so a rename makes them outdated.
func (r *Resolver) ForgetSearches() {
	r.smu.Lock()
	r.searches = nil
	r.smu.Unlock()
}

func clone(rs []scrape.Result) []scrape.Result { return append([]scrape.Result(nil), rs...) }

// search asks Torrentio and the Usenet indexers at once. One failing is
// fine when the other answers.
func (r *Resolver) search(ctx context.Context, m Movie) (torrents, nzbs []scrape.Result, partial bool, err error) {
	var terr, nerr error
	var wg sync.WaitGroup
	if r.Usenet != nil && r.Usenet.Ready() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			nzbs, nerr = r.Usenet.Search(ctx, m)
		}()
	}
	if len(r.providers()) > 0 {
		torrents, terr = r.torrentSearch(ctx, m)
	}
	wg.Wait()
	// Which episode is wanted, so the right file of a pack is picked.
	for i := range torrents {
		torrents[i].Season, torrents[i].Episode, torrents[i].Absolute = m.Season, m.Episode, m.Absolute
	}
	for i := range nzbs {
		nzbs[i].Season, nzbs[i].Episode, nzbs[i].Absolute = m.Season, m.Episode, m.Absolute
	}
	if terr != nil {
		slog.Warn("torrent search failed", "movie", m.Title, "err", terr)
	}
	if nerr != nil {
		slog.Warn("usenet search failed", "movie", m.Title, "err", nerr)
	}
	if len(torrents) == 0 && len(nzbs) == 0 {
		switch {
		case terr != nil && nerr != nil:
			return nil, nil, false, fmt.Errorf("search failed: torrents: %v; usenet: %v", terr, nerr)
		case terr != nil:
			return nil, nil, false, fmt.Errorf("scrape: %w", terr)
		case nerr != nil:
			return nil, nil, false, fmt.Errorf("usenet search: %w", nerr)
		case len(r.providers()) == 0 && (r.Usenet == nil || !r.Usenet.Ready()):
			return nil, nil, false, errors.New("no debrid account or Usenet provider configured")
		}
	}
	return torrents, nzbs, terr != nil || nerr != nil, nil
}

func scraperOf(r scrape.Result) string { return strings.ToLower(scraperTypeOf(r)) }

func scraperTypeOf(r scrape.Result) string {
	if r.ScraperType != "" {
		return r.ScraperType
	}
	return "Torrentio"
}

func (r *Resolver) sources() []scrape.Source {
	if r.Sources != nil {
		return r.Sources()
	}
	return []scrape.Source{scrape.TorrentioSource{Client: r.Scraper}, scrape.NyaaSource{Client: r.Scraper, Instance: "Nyaa"}}
}

// torrentSearch asks every scraper at once; anime episodes also by Kitsu
// id (Torrentio) and absolute number (Nyaa). It fails only when every
// scraper did and nothing was found.
func (r *Resolver) torrentSearch(ctx context.Context, m Movie) ([]scrape.Result, error) {
	q := scrape.Query{IMDbID: m.IMDbID, Title: m.Title, Year: m.Year, Season: m.Season, Episode: m.Episode}
	srcs := r.sources()
	var (
		mu   sync.Mutex
		out  []scrape.Result
		errs []error
		wg   sync.WaitGroup
	)
	add := func(rs []scrape.Result, err error) {
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs = append(errs, err)
		}
		out = append(out, rs...)
	}
	for _, src := range srcs {
		wg.Add(1)
		go func(src scrape.Source) {
			defer wg.Done()
			rs, err := src.Search(ctx, q)
			if err != nil {
				slog.Warn("scraper failed", "scraper", src.Name(), "title", m.Title, "err", err)
			}
			add(rs, err)
		}(src)
		if m.Anime && m.Absolute > 0 {
			switch s := src.(type) {
			case scrape.TorrentioSource:
				if r.KitsuID != nil {
					wg.Add(1)
					go func() { defer wg.Done(); add(r.kitsuResults(ctx, s.Client, m), nil) }()
				}
			case scrape.NyaaSource:
				wg.Add(1)
				go func() { defer wg.Done(); add(r.nyaaResults(ctx, s, m), nil) }()
			}
		}
	}
	wg.Wait()
	if len(out) == 0 && len(errs) > 0 && len(errs) >= len(srcs) {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

// nyaaResults searches nyaa.si for an anime episode: by absolute number
// ("Dragon Ball 001") and by title (season and series batches).
func (r *Resolver) nyaaResults(ctx context.Context, src scrape.NyaaSource, m Movie) []scrape.Result {
	pad := "%s %02d"
	n := 0
	for s, c := range m.SeasonCounts {
		if s > 0 {
			n += c
		}
	}
	if n > 99 {
		pad = "%s %03d"
	}
	var out []scrape.Result
	for _, q := range []string{fmt.Sprintf(pad, m.Title, m.Absolute), m.Title} {
		rs, err := src.Nyaa(ctx, q)
		if err != nil {
			slog.Warn("nyaa search failed", "query", q, "err", err)
			continue
		}
		for i := range rs { // the owner's name for it, which Versions refer to
			rs[i].Source = src.Instance
		}
		out = append(out, rs...)
	}
	return out
}

// kitsuResults asks Torrentio for an anime episode by Kitsu id and
// absolute number; nothing when Kitsu does not know the show.
func (r *Resolver) kitsuResults(ctx context.Context, c *scrape.Client, m Movie) []scrape.Result {
	id, err := r.KitsuID(ctx, m.Title, m.Year)
	if err != nil || id == 0 {
		if err != nil {
			slog.Warn("kitsu lookup failed", "show", m.Title, "err", err)
		}
		return nil
	}
	rs, err := c.Kitsu(ctx, id, m.Absolute)
	if err != nil {
		slog.Warn("torrentio kitsu search failed", "show", m.Title, "kitsu", id, "err", err)
	}
	return rs
}

// dedupeTorrents drops repeats of one torrent file (IMDb and Kitsu lists
// overlap).
func dedupeTorrents(rs []scrape.Result) []scrape.Result {
	seen := map[string]bool{}
	var out []scrape.Result
	for _, r := range rs {
		k := strings.ToLower(r.InfoHash)
		if k == "" {
			k = r.TorrentURL // hash not known yet
		}
		if r.FileIdx != nil {
			k += fmt.Sprintf("/%d", *r.FileIdx)
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, r)
	}
	return out
}

// fetchHashes gets the info hash of the top releases that only came with
// a .torrent link (Jackett), at once and only for those about to be tried.
func (r *Resolver) fetchHashes(ctx context.Context, options []*option) {
	var wg sync.WaitGroup
	for _, o := range options {
		if o.torrent == nil || o.torrent.InfoHash != "" || o.torrent.TorrentURL == "" {
			continue
		}
		wg.Add(1)
		go func(title string, res *scrape.Result) {
			defer wg.Done()
			hctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			h, err := scrape.HashFromTorrentURL(hctx, res.TorrentURL)
			if err != nil {
				slog.Info("no hash from .torrent link", "release", title, "err", err)
				return
			}
			res.InfoHash, res.Magnet = h, "magnet:?xt=urn:btih:"+h
		}(o.lead.Title, o.torrent)
	}
	wg.Wait()
}
