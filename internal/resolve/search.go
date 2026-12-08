package resolve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/debrid"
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

// patience is how long slow scrapers are waited for once others have found
// enough; searchTimeout ends the whole search.
const (
	patience      = 3 * time.Second
	searchTimeout = 60 * time.Second
)

// usenetPatience is how long the Usenet indexers are waited for. They answer
// in about a second; one that has not by then does not hold up the play, and
// what the others found is used.
const usenetPatience = 10 * time.Second

// usenetName stands for the indexers among the sources not answered yet.
const usenetName = "Usenet"

// found is what a search has so far.
type found struct {
	torrents, nzbs []scrape.Result
	waiting        []string // scrapers that have not answered yet
	err            error    // nothing was found because sources failed
}

// search is one title's search. It runs on its own, whoever asked: several
// viewers share it, and answers that come late are still kept.
type search struct {
	at     time.Time
	usenet chan struct{} // closed when the indexers have answered
	done   chan struct{} // closed when everything has

	mu             sync.Mutex
	torrents, nzbs []scrape.Result
	running        map[string]int // by scraper name
	terrs          []error
	nerr           error
	scrapers       int
}

// fresh reports whether the answers may still be used.
func (s *search) fresh(now time.Time) bool {
	select {
	case <-s.done:
	default:
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ttl := searchTTL
	switch {
	case s.nerr != nil || s.torrentErrLocked() != nil:
		ttl = failedTTL
	case len(s.torrents) == 0 && len(s.nzbs) == 0:
		ttl = emptyTTL
	}
	return now.Sub(s.at) < ttl
}

// torrentErrLocked: the scrapers failed only when every one did and nothing
// was found.
func (s *search) torrentErrLocked() error {
	if len(s.torrents) == 0 && len(s.terrs) > 0 && len(s.terrs) >= s.scrapers {
		return errors.Join(s.terrs...)
	}
	return nil
}

// soFar copies what has been found until now.
func (s *search) soFar() found {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := found{torrents: slices.Clone(s.torrents), nzbs: slices.Clone(s.nzbs), waiting: slices.Sorted(maps.Keys(s.running))}
	if len(f.torrents) == 0 && len(f.nzbs) == 0 && len(f.waiting) == 0 {
		terr := s.torrentErrLocked()
		switch {
		case terr != nil && s.nerr != nil:
			f.err = fmt.Errorf("search failed: torrents: %w; usenet: %w", terr, s.nerr)
		case terr != nil:
			f.err = fmt.Errorf("scrape: %w", terr)
		case s.nerr != nil:
			f.err = fmt.Errorf("usenet search: %w", s.nerr)
		}
	}
	return f
}

// first waits for everything, or until the scrapers have had their time and
// the Usenet indexers have answered: those are waited for (up to
// usenetPatience), as a torrent is not preferred over the same release on
// Usenet.
func (s *search) first(ctx context.Context) (found, error) {
	t := time.NewTimer(time.Until(s.at.Add(patience)))
	defer t.Stop()
	select {
	case <-s.done:
		return s.soFar(), nil
	case <-t.C:
	case <-ctx.Done():
		return found{}, ctx.Err()
	}
	u := time.NewTimer(time.Until(s.at.Add(usenetPatience)))
	defer u.Stop()
	select {
	case <-s.usenet:
	case <-u.C:
	case <-ctx.Done():
		return found{}, ctx.Err()
	}
	return s.soFar(), nil
}

// all waits for every source.
func (s *search) all(ctx context.Context) (found, error) {
	select {
	case <-s.done:
		return s.soFar(), nil
	case <-ctx.Done():
		return found{}, ctx.Err()
	}
}

func searchKey(m Movie) string { return fmt.Sprintf("%s|%d|%d", m.IMDbID, m.Season, m.Episode) }

// searchFor is the title's search: the one running or still fresh, else new.
func (r *Resolver) searchFor(m Movie) *search {
	k, now := searchKey(m), time.Now()
	r.smu.Lock()
	defer r.smu.Unlock()
	if s := r.searches[k]; s != nil && s.fresh(now) {
		return s
	}
	if r.searches == nil {
		r.searches = map[string]*search{}
	}
	if len(r.searches) >= maxSearches {
		for key, s := range r.searches {
			if !s.fresh(now) {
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
	s := r.startSearch(m)
	r.searches[k] = s
	return s
}

// ForgetSearches drops every cached search: results carry the name their
// scraper or indexer had, so a rename makes them outdated.
func (r *Resolver) ForgetSearches() {
	r.smu.Lock()
	r.searches = nil
	r.smu.Unlock()
}

// startSearch asks every scraper and the Usenet indexers at once; anime
// episodes also by Kitsu id (Torrentio) and absolute number (Nyaa).
func (r *Resolver) startSearch(m Movie) *search {
	s := &search{at: time.Now(), usenet: make(chan struct{}), done: make(chan struct{}), running: map[string]int{}}
	ctx, cancel := context.WithTimeout(context.Background(), searchTimeout)
	// Which episode is wanted, so the right file of a pack is picked.
	mark := func(rs []scrape.Result) []scrape.Result {
		for i := range rs {
			rs[i].Season, rs[i].Episode, rs[i].Absolute = m.Season, m.Episode, m.Absolute
		}
		return rs
	}
	var wg sync.WaitGroup
	if r.Usenet != nil && r.Usenet.Ready() {
		s.running[usenetName] = 1
		wg.Go(func() {
			defer close(s.usenet)
			err := r.Usenet.Search(ctx, m, func(rs []scrape.Result) {
				rs = mark(slices.Clone(rs))
				s.mu.Lock()
				s.nzbs = append(s.nzbs, rs...)
				s.mu.Unlock()
			})
			if err != nil {
				slog.Warn("usenet search failed", "movie", m.Title, "err", err)
			}
			s.mu.Lock()
			s.nerr = err
			delete(s.running, usenetName)
			s.mu.Unlock()
		})
	} else {
		close(s.usenet)
	}
	ask := func(name string, f func() ([]scrape.Result, error)) {
		s.mu.Lock()
		s.running[name]++
		s.mu.Unlock()
		wg.Go(func() {
			rs, err := f()
			took := time.Since(s.at).Round(time.Millisecond)
			if err != nil {
				slog.Warn("scraper failed", "scraper", name, "title", m.Title, "took", took, "err", err)
			} else {
				slog.Debug("scraper answered", "scraper", name, "title", m.Title, "results", len(rs), "took", took)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			s.torrents = append(s.torrents, mark(slices.Clone(rs))...)
			if err != nil {
				s.terrs = append(s.terrs, err)
			}
			if s.running[name]--; s.running[name] == 0 {
				delete(s.running, name)
			}
		})
	}
	for _, p := range r.providers() {
		if w, ok := p.(debrid.Warmer); ok {
			go w.Warm(context.WithoutCancel(ctx))
		}
	}
	if len(r.providers()) > 0 {
		q := scrape.Query{IMDbID: m.IMDbID, Title: m.Title, Year: m.Year, Season: m.Season, Episode: m.Episode}
		srcs := r.sources()
		s.mu.Lock()
		s.scrapers = len(srcs)
		s.mu.Unlock()
		for _, src := range srcs {
			ask(src.Name(), func() ([]scrape.Result, error) { return src.Search(ctx, q) })
			if !m.Anime || m.Absolute <= 0 {
				continue
			}
			switch x := src.(type) {
			case scrape.TorrentioSource:
				if r.KitsuID != nil {
					ask(x.Name(), func() ([]scrape.Result, error) { return r.kitsuResults(ctx, x.Client, m), nil })
				}
			case scrape.NyaaSource:
				ask(x.Name(), func() ([]scrape.Result, error) { return r.nyaaResults(ctx, x, m), nil })
			}
		}
	}
	go func() {
		wg.Wait()
		cancel()
		close(s.done)
	}()
	return s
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
	for i, q := range []string{fmt.Sprintf(pad, m.Title, m.Absolute), m.Title} {
		ask := func() ([]scrape.Result, error) { return src.Nyaa(ctx, q) }
		var rs []scrape.Result
		var err error
		if i == 1 { // the show's title: the same answer for every episode
			rs, err = scrape.Reuse("nyaa|"+q, ask)
		} else {
			rs, err = ask()
		}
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
