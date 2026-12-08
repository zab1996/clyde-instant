// Package resolve turns "play this movie in this Version" into a stream URL:
// scrape releases, filter and rank them the way cli_debrid does, then find
// the best one a debrid account has cached.
package resolve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/debrid"
	"github.com/zab1996/clyde-instant/internal/epmatch"
	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/scrape"
)

// MaxCandidates is how many ranked releases are tried before giving up.
const MaxCandidates = 8

// ttl is how long a resolved link is reused. Debrid links stay valid for
// hours; a failed read re-resolves sooner.
const ttl = 3 * time.Hour

// Movie is what the resolver needs to know about the title.
type Movie struct {
	IMDbID           string
	Title            string
	Year             int
	Runtime          int
	Genres           []string
	OriginalLanguage string

	// Episodes: Title is the show, Runtime the episode's length.
	Season, Episode int
	SeasonCounts    map[int]int // episodes per season, for pack sizes
	TVDBID          int
	Anime           bool
	Absolute        int // anime: episode counted from the start of the show
}

// IsEpisode reports whether m is a TV episode.
func (m Movie) IsEpisode() bool { return m.Season > 0 || m.Episode > 0 }

// Resolution is a playable release.
type Resolution struct {
	URL       string
	Filename  string
	Size      int64
	Release   string // release name
	Provider  string
	TorrentID string
	Score     float64
	At        time.Time
}

// Usenet finds and opens Usenet releases. Results carry NZBURL.
type Usenet interface {
	Ready() bool
	Search(ctx context.Context, m Movie) ([]scrape.Result, error)
	Open(ctx context.Context, res scrape.Result) (*Resolution, error)
}

type Resolver struct {
	Scraper *scrape.Client // Torrentio and Nyaa when Sources is nil (tests)
	// Sources are the enabled torrent scrapers, asked in parallel.
	Sources   func() []scrape.Source
	Providers []debrid.Provider // tried in order
	Settings  rank.Settings
	Usenet    Usenet // optional
	// KitsuID finds an anime's Kitsu id (Torrentio lists anime by it).
	KitsuID func(ctx context.Context, title string, year int) (int, error)

	mu      sync.Mutex
	cache   map[string]*Resolution
	group   map[string]*call
	records records

	// searches remembers what the scrapers and indexers answered, so a
	// Version change, a failover or a retry does not ask them again.
	smu      sync.Mutex
	searches map[string]searchEntry
}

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

// ForgetSearch drops a title's cached search (the "search again" button).
func (r *Resolver) ForgetSearch(m Movie) {
	r.smu.Lock()
	delete(r.searches, searchKey(m))
	r.smu.Unlock()
}

func clone(rs []scrape.Result) []scrape.Result { return append([]scrape.Result(nil), rs...) }

type call struct {
	done chan struct{}
	res  *Resolution
	err  error
}

func New(s *scrape.Client, providers []debrid.Provider, settings rank.Settings) *Resolver {
	return &Resolver{Scraper: s, Providers: providers, Settings: settings,
		cache: map[string]*Resolution{}, group: map[string]*call{}}
}

// SetProviders replaces the debrid accounts (e.g. after a key change).
func (r *Resolver) SetProviders(ps []debrid.Provider) {
	r.mu.Lock()
	r.Providers = ps
	r.mu.Unlock()
}

func (r *Resolver) providers() []debrid.Provider {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]debrid.Provider(nil), r.Providers...)
}

// Record returns one resolve record by id.
func (r *Resolver) Record(id int) (Record, bool) {
	for _, rec := range r.Records() {
		if rec.ID == id {
			return rec, true
		}
	}
	return Record{}, false
}

func key(m Movie, versionName string) string {
	return fmt.Sprintf("%s|%d|%d|%s", m.IMDbID, m.Season, m.Episode, versionName)
}

// Cached returns a still-valid resolution without resolving.
func (r *Resolver) Cached(m Movie, versionName string) *Resolution {
	r.mu.Lock()
	defer r.mu.Unlock()
	if res := r.cache[key(m, versionName)]; res != nil && time.Since(res.At) < ttl {
		return res
	}
	return nil
}

// Forget drops a resolution, e.g. after its link stopped working.
func (r *Resolver) Forget(m Movie, versionName string) {
	r.mu.Lock()
	delete(r.cache, key(m, versionName))
	r.mu.Unlock()
}

var errDryRun = errors.New("dry run: ranked only")

// Rank searches, filters and ranks like a resolve, without trying any
// release; the record says what would be tried, in order.
func (r *Resolver) Rank(ctx context.Context, m Movie, versionName string, v rank.Version) Record {
	_, _ = r.resolve(ctx, m, versionName, v, "", Options{DryRun: true})
	recs := r.Records()
	if len(recs) == 0 {
		return Record{}
	}
	return recs[0]
}

// Options narrow a resolve to what one kind of client can play.
type Options struct {
	// Key separates its cached resolutions from the default ones.
	Key string
	// Allow judges a release by name and, when the scraper gave one, the
	// file name: not allowed is dropped (with why), a bonus moves it up.
	Allow func(title, file string) (ok bool, why string, bonus float64)
	// Accept checks a working link before it is chosen (e.g. probes the
	// file); an error moves on to the next release without ranking again.
	Accept func(ctx context.Context, res *Resolution) error
	// MaxAccept bounds how many links Accept may turn down (0: no bound).
	MaxAccept int
	// DryRun stops after ranking: nothing is added to a debrid account.
	DryRun bool
	// FallbackFrom names the Version this one is the fallback of (for the
	// record); FallbackWhy is why that Version played nothing.
	FallbackFrom, FallbackWhy string
	// Exclude are releases already found unplayable for this client.
	Exclude map[string]bool
}

// Resolve returns a playable release, resolving at most once at a time per
// movie and Version.
func (r *Resolver) Resolve(ctx context.Context, m Movie, versionName string, v rank.Version) (*Resolution, error) {
	return r.ResolveWith(ctx, m, versionName, v, Options{})
}

// ResolveWith is Resolve for one kind of client (see Options).
func (r *Resolver) ResolveWith(ctx context.Context, m Movie, versionName string, v rank.Version, opts Options) (*Resolution, error) {
	k := key(m, versionName+opts.Key)
	r.mu.Lock()
	if res := r.cache[k]; res != nil && time.Since(res.At) < ttl {
		r.mu.Unlock()
		return res, nil
	}
	if c, ok := r.group[k]; ok {
		r.mu.Unlock()
		select {
		case <-c.done:
			return c.res, c.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c := &call{done: make(chan struct{})}
	r.group[k] = c
	r.mu.Unlock()

	c.res, c.err = r.resolve(ctx, m, versionName, v, "", opts)
	r.mu.Lock()
	delete(r.group, k)
	if c.err == nil {
		r.cache[k] = c.res
	}
	r.mu.Unlock()
	close(c.done)
	return c.res, c.err
}

// narrow applies a client's Options to the ranking: disallowed and excluded
// releases are dropped (recorded with the reason), bonuses re-sort it.
func (r *Resolver) narrow(ranked []*rank.Candidate, opts Options) ([]*rank.Candidate, map[string]float64) {
	type scored struct {
		c     *rank.Candidate
		score float64
	}
	var keep []scored
	for _, c := range ranked {
		if opts.Exclude[c.Title] {
			c.Reason = "Tried for this device: not playable as it is"
			continue
		}
		bonus := 0.0
		if opts.Allow != nil {
			ok, why, b := opts.Allow(c.Title, c.File)
			if !ok {
				c.Reason = why
				continue
			}
			bonus = b
		}
		keep = append(keep, scored{c, c.Score.Total + bonus})
	}
	sort.SliceStable(keep, func(i, j int) bool { return keep[i].score > keep[j].score })
	out := make([]*rank.Candidate, len(keep))
	bonus := map[string]float64{}
	for i, k := range keep {
		out[i] = k.c
		if b := k.score - k.c.Score.Total; b != 0 {
			bonus[k.c.Title] = b
		}
	}
	return out, bonus
}

// MaxFallbacks bounds a chain of fallback Versions (A -> B -> C -> D).
const MaxFallbacks = 3

// FallbackOf is a Version's fallback Version as Clyde stores it ("None" or
// missing: none).
func FallbackOf(v rank.Version) string {
	fb := strings.TrimSpace(v.String("fallback_version", ""))
	if strings.EqualFold(fb, "none") {
		return ""
	}
	return fb
}

// ResolveFallback resolves with a Version and, when it plays nothing (no
// release passes its filters, or none of its releases works), with its
// fallback Version, following the chain as Clyde does when an item fails;
// loops and missing Versions end it. The search is cached, so a fallback
// costs no new scraping. It returns the Version that played.
func (r *Resolver) ResolveFallback(ctx context.Context, m Movie, name string, v rank.Version,
	lookup func(string) (rank.Version, bool), opts Options) (*Resolution, string, error) {
	tried := map[string]bool{}
	var firstErr error
	for step := 0; ; step++ {
		tried[name] = true
		res, err := r.ResolveWith(ctx, m, name, v, opts)
		if err == nil {
			return res, name, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		next := FallbackOf(v)
		if ctx.Err() != nil || next == "" || tried[next] || step >= MaxFallbacks {
			return nil, name, firstErr
		}
		nv, ok := lookup(next)
		if !ok {
			slog.Warn("fallback Version does not exist", "version", name, "fallback", next)
			return nil, name, firstErr
		}
		opts.FallbackFrom, opts.FallbackWhy = name, err.Error()
		name, v = next, nv
	}
}

// Again finds a fresh link for one release (failover when its link stops
// working): the same search and ranking, but only that release is tried, on
// every account and Usenet. The result replaces the cached resolution.
func (r *Resolver) Again(ctx context.Context, m Movie, versionName string, v rank.Version, release string) (*Resolution, error) {
	res, err := r.resolve(ctx, m, versionName, v, release, Options{})
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.cache[key(m, versionName)] = res
	r.mu.Unlock()
	return res, nil
}

// resolve searches, ranks and tries releases best first; only, when set,
// limits the attempt to that one release.
func (r *Resolver) resolve(ctx context.Context, m Movie, versionName string, v rank.Version, only string, opts Options) (out *Resolution, err error) {
	start := time.Now()
	name := m.Title
	if m.IsEpisode() {
		name = fmt.Sprintf("%s S%02dE%02d", m.Title, m.Season, m.Episode)
	}
	rec := &Record{Movie: name, Year: m.Year, Version: versionName, At: start, mu: &sync.Mutex{},
		Client: strings.Trim(opts.Key, " ()"), FallbackFrom: opts.FallbackFrom, FallbackWhy: opts.FallbackWhy}
	if only != "" {
		rec.Version += " (failover)"
	}
	var allCands []*rank.Candidate
	defer func() {
		rec.explainTopPick(allCands)
		rec.Took = time.Since(start)
		if err != nil {
			rec.Err = err.Error()
		}
		r.records.add(rec)
	}()
	torrents, nzbs, err := r.cachedSearch(ctx, m)
	if err != nil {
		return nil, err
	}
	results := append(append([]scrape.Result(nil), torrents...), nzbs...)
	rec.Scraped = len(results)
	if len(results) == 0 {
		return nil, errors.New("no releases found yet")
	}
	cands := make([]*rank.Candidate, 0, len(results))
	byTitle := map[string]scrape.Result{}    // torrent per title
	nzbByTitle := map[string]scrape.Result{} // Usenet release per title
	torrents = dedupeTorrents(torrents)
	for _, res := range torrents {
		// Filename/BingeGroup stay out of ranking: cli_debrid never sees
		// them for Torrentio results.
		cands = append(cands, &rank.Candidate{
			Release:   &rank.Release{Title: res.Title, Source: res.Source, Scraper: scraperOf(res)},
			RawSizeGB: res.SizeGB, ScraperType: scraperTypeOf(res), SizePerFile: m.IsEpisode() && res.FileIdx != nil,
			File: res.Filename,
		})
		if _, ok := byTitle[res.Title]; !ok {
			byTitle[res.Title] = res
		}
	}
	for _, res := range nzbs {
		cands = append(cands, &rank.Candidate{
			Release:   &rank.Release{Title: res.Title, Source: res.Source, Scraper: "newznab"},
			RawSizeGB: res.SizeGB, ScraperType: "Newznab", Protocol: "nzb",
		})
		if _, ok := nzbByTitle[res.Title]; !ok {
			nzbByTitle[res.Title] = res
		}
	}
	lang := preferredLanguage(v)
	q := rank.FilterQuery{Title: m.Title, Year: m.Year, Runtime: m.Runtime, Genres: m.Genres, IMDbID: m.IMDbID}
	if m.IsEpisode() {
		q.Episode = &rank.EpisodeTarget{Season: m.Season, Episode: m.Episode, SeasonCounts: m.SeasonCounts,
			Anime: m.Anime, Absolute: m.Absolute}
	}
	ranked := rank.Pick(cands, q, v, r.Settings, lang, m.OriginalLanguage)
	allCands = cands
	var bonus map[string]float64
	if opts.Allow != nil || len(opts.Exclude) > 0 {
		if len(ranked) > 0 {
			rec.TopPick = ranked[0].Title
		}
		ranked, bonus = r.narrow(ranked, opts)
	}
	slog.Info("ranked releases", "movie", m.Title, "version", versionName, "scraped", len(results), "kept", len(ranked))
	kept := map[*rank.Candidate]bool{}
	for _, c := range ranked {
		kept[c] = true
		rec.Ranked = append(rec.Ranked, Ranked{Title: c.Title, SizeGB: c.SizeGB, Score: c.Score, Bonus: bonus[c.Title]})
	}
	for _, c := range cands {
		switch {
		case c.Reason != "":
			rec.Rejected = append(rec.Rejected, Rejected{c.Title, c.Reason})
		case !kept[c]:
			rec.Rejected = append(rec.Rejected, Rejected{c.Title, "Same title as a kept release"})
		}
	}
	if len(ranked) == 0 {
		return nil, errors.New("no release passes the Version's filters")
	}
	if opts.DryRun {
		return nil, errDryRun
	}
	if len(ranked) > MaxCandidates {
		ranked = ranked[:MaxCandidates]
	}

	r.fetchHashes(ctx, ranked, byTitle)
	var hashes []string
	for _, c := range ranked {
		if t, ok := byTitle[c.Title]; ok && t.InfoHash != "" {
			hashes = append(hashes, t.InfoHash)
		}
	}
	providers := r.providers()
	cachedOn := map[string]map[string]bool{} // provider -> hash -> cached
	for _, p := range providers {
		if bulk, ok := p.(debrid.InstantAvailabilityBulkProvider); ok {
			if m, err := bulk.CheckInstantAvailabilityBulk(ctx, hashes); err == nil {
				cachedOn[p.Name()] = lowerKeys(m)
			} else {
				slog.Warn("cache check failed", "provider", p.Name(), "err", err)
			}
		}
	}

	if only != "" {
		var kept []*rank.Candidate
		for _, c := range ranked {
			if c.Title == only {
				kept = append(kept, c)
			}
		}
		if len(kept) == 0 {
			return nil, fmt.Errorf("release %q is no longer offered", only)
		}
		ranked = kept
	}
	var errs []string
	refused := 0
	refusedHash := map[string]bool{} // torrents Accept turned down, under any name
	for _, c := range ranked {
		if res, ok := byTitle[c.Title]; ok && refusedHash[strings.ToLower(res.InfoHash)] {
			if _, alsoNZB := nzbByTitle[c.Title]; !alsoNZB {
				rec.attempt(c.Title, "", "skipped: same torrent as a release already turned down")
				continue
			}
		}
		var eligible []debrid.Provider
		res, isTorrent := byTitle[c.Title]
		if isTorrent {
			for _, p := range providers {
				if ok, why := rank.AccountAllows(res.Title, res.Filename, v, p.Name()); !ok {
					rec.attempt(c.Title, p.Name(), "skipped: "+why)
					continue
				}
				if known, ok := cachedOn[p.Name()]; ok && !known[strings.ToLower(res.InfoHash)] {
					rec.attempt(c.Title, p.Name(), "not cached (cache check)")
					continue
				}
				eligible = append(eligible, p)
			}
		}
		var nzb *scrape.Result
		if n, ok := nzbByTitle[c.Title]; ok && r.Usenet != nil {
			nzb = &n
		}
		out, attemptErrs := r.tryRelease(ctx, eligible, res, nzb)
		for prov, err := range attemptErrs {
			errs = append(errs, fmt.Sprintf("%s via %s: %v", c.Title, prov, err))
			rec.attempt(c.Title, prov, err.Error())
			slog.Info("release not usable", "release", c.Title, "provider", prov, "err", err)
		}
		if out == nil {
			continue
		}
		if opts.Accept != nil {
			out.Release = c.Title
			if aerr := opts.Accept(ctx, out); aerr != nil {
				if res, ok := byTitle[c.Title]; ok && res.InfoHash != "" {
					refusedHash[strings.ToLower(res.InfoHash)] = true
				}
				rec.attempt(c.Title, out.Provider, "not playable here: "+aerr.Error())
				errs = append(errs, fmt.Sprintf("%s: %v", c.Title, aerr))
				refused++
				if opts.MaxAccept > 0 && refused >= opts.MaxAccept {
					return nil, fmt.Errorf("none of the %d releases tried plays here: %s", refused, aerr)
				}
				continue
			}
		}
		rec.attempt(c.Title, out.Provider, "")
		out.Release, out.Score, out.At = c.Title, c.Score.Total, time.Now()
		rec.Chosen, rec.Provider = c.Title, out.Provider
		slog.Info("resolved", "movie", m.Title, "version", versionName, "release", c.Title,
			"provider", out.Provider, "score", c.Score.Total, "took", time.Since(start).Round(time.Millisecond))
		return out, nil
	}
	return nil, fmt.Errorf("none of the top %d releases is playable: %s", len(ranked), strings.Join(errs, "; "))
}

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
	for i := range torrents {
		torrents[i].Season, torrents[i].Episode, torrents[i].Absolute = m.Season, m.Episode, m.Absolute
	}
	for i := range nzbs {
		nzbs[i].Season, nzbs[i].Episode, nzbs[i].Absolute = m.Season, m.Episode, m.Absolute
	}
	wg.Wait()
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
	switch {
	case r.ScraperType != "":
		return r.ScraperType
	case r.Source == "Nyaa":
		return "Nyaa"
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
				go func() { defer wg.Done(); add(r.nyaaResults(ctx, s.Client, m), nil) }()
			}
		}
	}
	wg.Wait()
	if len(out) == 0 && len(errs) > 0 && len(errs) >= len(srcs) {
		return nil, errors.Join(errs...)
	}
	return out, nil
}

// fetchHashes gets the info hash of the top releases that only came with
// a .torrent link (Jackett), at once and only for those about to be tried.
func (r *Resolver) fetchHashes(ctx context.Context, ranked []*rank.Candidate, byTitle map[string]scrape.Result) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, c := range ranked {
		res, ok := byTitle[c.Title]
		if !ok || res.InfoHash != "" || res.TorrentURL == "" {
			continue
		}
		wg.Add(1)
		go func(title string, res scrape.Result) {
			defer wg.Done()
			hctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			h, err := scrape.HashFromTorrentURL(hctx, res.TorrentURL)
			if err != nil {
				slog.Info("no hash from .torrent link", "release", title, "err", err)
				return
			}
			res.InfoHash, res.Magnet = h, "magnet:?xt=urn:btih:"+h
			mu.Lock()
			byTitle[title] = res
			mu.Unlock()
		}(c.Title, res)
	}
	wg.Wait()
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

// nyaaResults searches nyaa.si for an anime episode: by absolute number
// ("Dragon Ball 001") and by title (season and series batches).
func (r *Resolver) nyaaResults(ctx context.Context, c *scrape.Client, m Movie) []scrape.Result {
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
		rs, err := c.Nyaa(ctx, q)
		if err != nil {
			slog.Warn("nyaa search failed", "query", q, "err", err)
			continue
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

// tryRelease tries one release on every source that has it at once (debrid
// accounts for the torrent, Usenet for the NZB) and takes the first that
// works. Late debrid winners have the torrent removed again.
func (r *Resolver) tryRelease(ctx context.Context, eligible []debrid.Provider, torrent scrape.Result, nzb *scrape.Result) (*Resolution, map[string]error) {
	if nzb == nil {
		return race(ctx, eligible, torrent)
	}
	if len(eligible) == 0 {
		out, err := r.Usenet.Open(ctx, *nzb)
		if err != nil {
			return nil, map[string]error{"usenet": err}
		}
		return out, nil
	}
	type result struct {
		out  *Resolution
		errs map[string]error
	}
	tc, uc := make(chan result, 1), make(chan result, 1)
	go func() { o, e := race(ctx, eligible, torrent); tc <- result{o, e} }()
	go func() {
		o, err := r.Usenet.Open(ctx, *nzb)
		if err != nil {
			uc <- result{nil, map[string]error{"usenet": err}}
			return
		}
		uc <- result{o, nil}
	}()
	errs := map[string]error{}
	for pending := 2; pending > 0; pending-- {
		var got result
		var fromTorrent bool
		select {
		case got = <-tc:
			fromTorrent = true
		case got = <-uc:
		}
		for k, v := range got.errs {
			errs[k] = v
		}
		if got.out == nil {
			continue
		}
		if !fromTorrent && pending == 2 {
			// Usenet won: drop the debrid torrent if it also comes through.
			go func() {
				if late := <-tc; late.out != nil {
					for _, p := range eligible {
						if p.Name() == late.out.Provider {
							_ = p.DeleteTorrent(context.Background(), late.out.TorrentID)
						}
					}
				}
			}()
		}
		return got.out, errs
	}
	return nil, errs
}

// race tries one release on every eligible provider at once and returns
// whichever confirms it cached first; there is no preferred provider. A
// slower provider that also succeeds has the release removed again.
func race(ctx context.Context, providers []debrid.Provider, res scrape.Result) (*Resolution, map[string]error) {
	type outcome struct {
		p   debrid.Provider
		out *Resolution
		err error
	}
	errs := map[string]error{}
	if len(providers) == 0 {
		return nil, errs
	}
	ch := make(chan outcome, len(providers))
	for _, p := range providers {
		go func(p debrid.Provider) {
			out, err := tryProvider(ctx, p, res)
			ch <- outcome{p, out, err}
		}(p)
	}
	var winner *Resolution
	pending := len(providers)
	for pending > 0 {
		o := <-ch
		pending--
		switch {
		case o.err != nil:
			errs[o.p.Name()] = o.err
		case winner == nil:
			winner = o.out
			if pending > 0 {
				// Clean up after the others without making the viewer wait.
				go func(n int) {
					for ; n > 0; n-- {
						if late := <-ch; late.err == nil {
							_ = late.p.DeleteTorrent(context.Background(), late.out.TorrentID)
						}
					}
				}(pending)
				return winner, errs
			}
		default:
			_ = o.p.DeleteTorrent(context.Background(), o.out.TorrentID)
		}
	}
	return winner, errs
}

func lowerKeys(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	for k, v := range m {
		out[strings.ToLower(k)] = v
	}
	return out
}

// preferredLanguage is how scrape() picks preferred_language from the
// Version's language_code.
func preferredLanguage(v rank.Version) string {
	var langs, nonEn []string
	for _, l := range strings.Split(v.String("language_code", ""), ",") {
		if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
			langs = append(langs, l)
			if l != "en" {
				nonEn = append(nonEn, l)
			}
		}
	}
	if len(nonEn) > 0 {
		return nonEn[0]
	}
	if len(langs) > 0 {
		return langs[0]
	}
	return ""
}

var videoExt = map[string]bool{".mkv": true, ".mp4": true, ".m4v": true, ".avi": true, ".mov": true, ".ts": true, ".m2ts": true, ".wmv": true, ".webm": true}

// tryProvider adds the release, keeps only its main video file, and returns
// a direct link if the provider has it cached. Uncached torrents are removed
// again so nothing is left downloading on the account.
func tryProvider(ctx context.Context, p debrid.Provider, res scrape.Result) (*Resolution, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	added, err := p.AddMagnet(ctx, res.Magnet)
	if err != nil {
		return nil, fmt.Errorf("add: %w", err)
	}
	keep := false
	defer func() {
		if !keep {
			_ = p.DeleteTorrent(context.Background(), added.ID)
		}
	}()
	info, err := p.GetTorrentInfo(ctx, added.ID)
	if err != nil {
		return nil, fmt.Errorf("info: %w", err)
	}
	idx := mainVideo(info.Files, res.FileIdx, res.Season, res.Episode, res.Absolute)
	if idx < 0 {
		return nil, errors.New("no video file")
	}
	file := info.Files[idx]
	if err := p.SelectFiles(ctx, added.ID, strconv.Itoa(file.ID)); err != nil {
		return nil, fmt.Errorf("select: %w", err)
	}
	info, err = p.GetTorrentInfo(ctx, added.ID)
	if err != nil {
		return nil, fmt.Errorf("info: %w", err)
	}
	if strings.ToLower(info.Status) != "downloaded" {
		return nil, fmt.Errorf("not cached (status %s)", info.Status)
	}
	link := ""
	if p.Name() == "torbox" {
		// TorBox lists one link per file, in file order.
		for i, f := range info.Files {
			if f.ID == file.ID && i < len(info.Links) {
				link = info.Links[i]
			}
		}
	} else if len(info.Links) > 0 {
		link = info.Links[0] // only the one file is selected
	}
	if link == "" {
		return nil, errors.New("no link for the video file")
	}
	un, err := p.UnrestrictLink(ctx, link)
	if err != nil {
		return nil, fmt.Errorf("unrestrict: %w", err)
	}
	keep = true
	name := un.Filename
	if name == "" {
		name = path.Base(file.Path)
	}
	size := un.Filesize
	if size == 0 {
		size = file.Bytes // TorBox's requestdl does not report a size
	}
	return &Resolution{URL: un.DownloadURL, Filename: name, Size: size, Provider: p.Name(), TorrentID: added.ID}, nil
}

// mainVideo picks the file Torrentio pointed at (fileIdx) when it is a video,
// else the largest video. For an episode (season > 0) inside a pack, fileIdx
// is only trusted when that file's name is the episode; otherwise the file
// named for the episode is used, and -1 when no file is.
func mainVideo(files []debrid.File, fileIdx *int, season, episode, absolute int) int {
	is := func(name string) bool {
		return epmatch.Is(name, season, episode) || (absolute > 0 && epmatch.IsAbsolute(name, absolute))
	}
	var videos []int
	for i, f := range files {
		if videoExt[strings.ToLower(path.Ext(f.Path))] && !strings.Contains(strings.ToLower(f.Path), "sample") {
			videos = append(videos, i)
		}
	}
	if len(videos) == 0 {
		return -1
	}
	if season > 0 && len(videos) > 1 {
		if fileIdx != nil && *fileIdx >= 0 && *fileIdx < len(files) && is(files[*fileIdx].Path) {
			return *fileIdx
		}
		var named []int
		for _, i := range videos {
			if is(files[i].Path) {
				named = append(named, i)
			}
		}
		if len(named) == 0 {
			return -1
		}
		videos = named
	}
	if fileIdx != nil {
		for _, i := range videos {
			if i == *fileIdx {
				return i
			}
		}
	}
	sort.Slice(videos, func(a, b int) bool { return files[videos[a]].Bytes > files[videos[b]].Bytes })
	return videos[0]
}
