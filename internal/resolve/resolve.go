// Package resolve turns "play this movie in this Version" into a stream URL:
// scrape releases, filter and rank them the way cli_debrid does, then find
// the best one a debrid account has cached.
package resolve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/debrid"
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

	// added: this resolve put the torrent on the account, so it may be
	// removed again. One that was there before belongs to the owner.
	added bool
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
	round   int // part of both maps' keys; see ForgetPicks
	records records
	blocked blockList

	// searches remembers what the scrapers and indexers answered, so a
	// Version change, a failover or a retry does not ask them again.
	smu      sync.Mutex
	searches map[string]searchEntry
}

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

// keyLocked names a title's pick with a Version, for one kind of client.
func (r *Resolver) keyLocked(m Movie, versionName, optsKey string) string {
	return fmt.Sprintf("%d|%s|%d|%d|%s%s", r.round, m.IMDbID, m.Season, m.Episode, versionName, optsKey)
}

// ForgetPicks drops every picked release: a Version changed, so the same
// title may now get another. Cached searches stay.
func (r *Resolver) ForgetPicks() {
	r.mu.Lock()
	r.cache = map[string]*Resolution{}
	r.round++ // a resolve still running does not count for the new Versions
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

// Resolve returns a playable release, resolving at most once at a time per
// movie and Version.
func (r *Resolver) Resolve(ctx context.Context, m Movie, versionName string, v rank.Version) (*Resolution, error) {
	return r.ResolveWith(ctx, m, versionName, v, Options{})
}

// ResolveWith is Resolve for one kind of client (see Options).
func (r *Resolver) ResolveWith(ctx context.Context, m Movie, versionName string, v rank.Version, opts Options) (*Resolution, error) {
	r.mu.Lock()
	k := r.keyLocked(m, versionName, opts.Key)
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
		r.keepLocked(k, c.res)
	}
	r.mu.Unlock()
	close(c.done)
	return c.res, c.err
}

// keepLocked remembers a resolution and drops the expired ones.
func (r *Resolver) keepLocked(k string, res *Resolution) {
	for old, x := range r.cache {
		if time.Since(x.At) >= ttl {
			delete(r.cache, old)
		}
	}
	r.cache[k] = res
}

// Again finds a fresh link for one release (failover when its link stops
// working): the same search and ranking, but only that release is tried, on
// every account and Usenet. versionName, v and optsKey (Options.Key) are the
// ones it was picked with; the result replaces that cached resolution.
func (r *Resolver) Again(ctx context.Context, m Movie, versionName string, v rank.Version, optsKey, release string) (*Resolution, error) {
	res, err := r.resolve(ctx, m, versionName, v, release, Options{})
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.keepLocked(r.keyLocked(m, versionName, optsKey), res)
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
	searched := time.Now()
	results := append(append([]scrape.Result(nil), torrents...), nzbs...)
	rec.Scraped = len(results)
	if len(results) == 0 {
		return nil, errors.New("no releases found yet")
	}
	cands := make([]*rank.Candidate, 0, len(results))
	src := map[*rank.Candidate]scrape.Result{}
	torrents = dedupeTorrents(torrents)
	for _, res := range torrents {
		// Filename/BingeGroup stay out of ranking: cli_debrid never sees
		// them for Torrentio results.
		cands = append(cands, &rank.Candidate{
			Release:   &rank.Release{Title: res.Title, Source: versionSource(v, res.Source), Scraper: scraperOf(res)},
			RawSizeGB: res.SizeGB, ScraperType: scraperTypeOf(res), SizePerFile: m.IsEpisode() && res.FileIdx != nil,
			File: res.Filename,
		})
		src[cands[len(cands)-1]] = res
	}
	for _, res := range nzbs {
		cands = append(cands, &rank.Candidate{
			Release:   &rank.Release{Title: res.Title, Source: versionSource(v, res.Source), Scraper: "newznab"},
			RawSizeGB: res.SizeGB, ScraperType: "Newznab", Protocol: "nzb",
		})
		src[cands[len(cands)-1]] = res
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
	slog.Info("ranked releases", "movie", name, "version", versionName, "scraped", len(results), "kept", len(ranked),
		"search", searched.Sub(start).Round(time.Millisecond), "rank", time.Since(searched).Round(time.Millisecond))
	kept := map[*rank.Candidate]bool{}
	for _, c := range ranked {
		kept[c] = true
	}
	options := pairUp(ranked, src)
	for _, o := range options {
		c := o.lead
		rec.Ranked = append(rec.Ranked, Ranked{Title: c.Title, SizeGB: c.SizeGB, Score: c.Score, Bonus: bonus[c.Title], On: o.on()})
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
	if only != "" {
		var same []*option
		for _, o := range options {
			if o.named(only) {
				same = append(same, o)
			}
		}
		if len(same) == 0 {
			return nil, fmt.Errorf("release %q is no longer offered", only)
		}
		options = same
	}
	if len(options) > MaxCandidates {
		options = options[:MaxCandidates]
	}

	r.fetchHashes(ctx, options)
	var hashes []string
	for _, o := range options {
		if o.torrent != nil && o.torrent.InfoHash != "" {
			hashes = append(hashes, o.torrent.InfoHash)
		}
	}
	providers := r.providers()
	cachedOn := map[string]map[string]bool{} // provider -> hash -> cached
	for _, p := range providers {
		if bulk, ok := p.(debrid.InstantAvailabilityBulkProvider); ok && len(hashes) > 0 {
			if known, err := bulk.CheckInstantAvailabilityBulk(ctx, hashes); err == nil {
				cachedOn[p.Name()] = lowerKeys(known)
			} else {
				slog.Warn("cache check failed", "provider", p.Name(), "err", err)
			}
		}
	}

	var errs []string
	refused := 0
	refusedHash := map[string]bool{} // torrents Accept turned down, under any name
	for _, o := range options {
		c := o.lead
		if o.torrent != nil && refusedHash[strings.ToLower(o.torrent.InfoHash)] {
			if o.nzb == nil {
				rec.attempt(c.Title, "", "skipped: same torrent as a release already turned down")
				continue
			}
			o.torrent = nil
		}
		var eligible []debrid.Provider
		var res scrape.Result
		if o.torrent != nil && o.torrent.InfoHash == "" {
			rec.attempt(c.Title, "", "skipped: its .torrent link gave no hash")
		} else if o.torrent != nil {
			res = *o.torrent
			for _, p := range providers {
				if ok, why := rank.AccountAllows(res.Title, res.Filename, v, p.Name()); !ok {
					rec.attempt(c.Title, p.Name(), "skipped: "+why)
					continue
				}
				if r.blocked.has(p.Name(), res.InfoHash) {
					rec.attempt(c.Title, p.Name(), "skipped: the account said it is blocked")
					continue
				}
				if known, ok := cachedOn[p.Name()]; ok && !known[strings.ToLower(res.InfoHash)] {
					rec.attempt(c.Title, p.Name(), "not cached (cache check)")
					continue
				}
				eligible = append(eligible, p)
			}
		}
		out, attemptErrs := r.tryRelease(ctx, eligible, res, o.nzb)
		for prov, err := range attemptErrs {
			if errors.Is(err, debrid.ErrBlocked) {
				r.blocked.add(prov, res.InfoHash)
			}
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
				for _, p := range eligible {
					if p.Name() == out.Provider {
						go remove(p, out) // nothing unplayed stays on the account
					}
				}
				if res.InfoHash != "" {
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
		slog.Info("resolved", "movie", name, "version", versionName, "release", c.Title,
			"provider", out.Provider, "score", c.Score.Total, "took", time.Since(start).Round(time.Millisecond))
		return out, nil
	}
	return nil, fmt.Errorf("none of the top %d releases is playable: %s", len(options), strings.Join(errs, "; "))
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
