// Package resolve turns "play this movie in this Version" into a stream URL:
// scrape releases, filter and rank them the way cli_debrid does, then find
// the best one a debrid account has cached.
package resolve

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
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
	// nzb is the NZB a Usenet resolution was opened from (see Broke).
	nzb string
}

// Usenet finds and opens Usenet releases. Results carry NZBURL.
type Usenet interface {
	Ready() bool
	// Search asks every indexer at once and hands each answer to found as it
	// comes (from any goroutine); it fails only when every search does.
	Search(ctx context.Context, m Movie, found func([]scrape.Result)) error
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
	// Pins are the releases the owner chose per title; optional.
	Pins *Pins

	mu      sync.Mutex
	cache   map[string]*Resolution
	nzbOf   map[string]string    // stream URL -> NZB, for Usenet resolutions
	broken  map[string]time.Time // NZBs that broke during play
	group   map[string]*call
	round   int // part of both maps' keys; see ForgetPicks
	records records
	blocked blockList

	// searches remembers what the scrapers and indexers answered, so a
	// Version change, a failover or a retry does not ask them again.
	smu      sync.Mutex
	searches map[string]*search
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

// brokenFor is how long a copy that broke during play is left out.
const brokenFor = 6 * time.Hour

// Broke says the Usenet stream at url stopped playing (articles gone past
// what can be played over): its NZB is left out when the release is looked
// for again, so another copy (another indexer's, or a debrid torrent of the
// same release) takes over. Debrid links are not marked: a fresh link for
// the same torrent is what fixes those.
func (r *Resolver) Broke(url string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	nzb, ok := r.nzbOf[url]
	if !ok {
		return
	}
	if r.broken == nil {
		r.broken = map[string]time.Time{}
	}
	for k, at := range r.broken {
		if time.Since(at) > brokenFor {
			delete(r.broken, k)
		}
	}
	r.broken[nzb] = time.Now()
}

func (r *Resolver) isBroken(nzb string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.broken[nzb]
	return ok && time.Since(at) <= brokenFor
}

// enough is how many releases must pass the Version before slow scrapers are
// no longer waited for.
const enough = 3

// goAhead reports whether options can be tried while the scrapers in waiting
// have not answered: there is a choice, and none of them has a higher priority
// in the Version than where the best release was found.
func goAhead(v rank.Version, options []*option, waiting []string) bool {
	if len(options) < enough {
		return false
	}
	if !v.Bool("enable_scraper_priorities", false) {
		return true
	}
	from, _, _ := strings.Cut(options[0].lead.Source, " - ")
	best := Priority(v, from)
	for _, name := range waiting {
		if Priority(v, name) > best {
			return false
		}
	}
	return true
}

// resolve searches, ranks and tries releases best first; only, when set,
// limits the attempt to that one release. When the first picks were made
// without slow scrapers and none works, theirs are tried too.
func (r *Resolver) resolve(ctx context.Context, m Movie, versionName string, v rank.Version, only string, opts Options) (out *Resolution, err error) {
	start := time.Now()
	name := m.Title
	if m.IsEpisode() {
		name = fmt.Sprintf("%s S%02dE%02d", m.Title, m.Season, m.Episode)
	}
	rec := &Record{Movie: name, Year: m.Year, Version: versionName, At: start, mu: &sync.Mutex{},
		Client: strings.Trim(opts.Key, " ()"), FallbackFrom: opts.FallbackFrom, FallbackWhy: opts.FallbackWhy,
		Key: TitleKey(m), Pinned: r.Pins.Get(TitleKey(m))}
	if only != "" {
		rec.Version += " (failover)"
	}
	var cands []*rank.Candidate
	defer func() {
		rec.explainTopPick(cands)
		rec.Took = time.Since(start)
		if err != nil {
			rec.Err, rec.Next = err.Error(), opts.Next
		}
		r.records.add(rec)
	}()
	if len(r.providers()) == 0 && (r.Usenet == nil || !r.Usenet.Ready()) {
		return nil, errors.New("no debrid account or Usenet provider configured")
	}

	s := r.searchFor(m)
	var f found
	var options []*option
	rankFound := func() error {
		searched := time.Now()
		var rerr error
		options, cands, rerr = r.rankFound(rec, m, v, f, only, opts)
		slog.Info("ranked releases", "movie", name, "version", versionName, "scraped", rec.Scraped, "kept", len(options),
			"search", searched.Sub(start).Round(time.Millisecond), "rank", time.Since(searched).Round(time.Millisecond),
			"rejected_why", rejectedWhy(rec.Rejected))
		logCandidates(name, rec)
		return rerr
	}
	if f, err = s.first(ctx); err != nil {
		return nil, err
	}
	err = rankFound()
	if len(f.waiting) > 0 && (opts.DryRun || (only == "" && !goAhead(v, options, f.waiting)) || (only != "" && err != nil)) {
		if f, err = s.all(ctx); err != nil {
			return nil, err
		}
		err = rankFound()
	}
	if err != nil {
		return nil, err
	}
	if opts.DryRun {
		return nil, errDryRun
	}

	t := &trial{r: r, rec: rec, v: v, opts: opts, refusedHash: map[string]bool{}, tried: map[string]bool{}}
	if rec.Late = f.waiting; len(f.waiting) > 0 {
		slog.Info("not waiting for slow scrapers", "movie", name, "scrapers", strings.Join(f.waiting, ", "))
	}
	out, score := t.run(ctx, options)
	if out == nil && !t.over && len(f.waiting) > 0 {
		if f, err = s.all(ctx); err != nil {
			return nil, err
		}
		rec.Late = nil
		if err = rankFound(); err != nil {
			return nil, err
		}
		out, score = t.run(ctx, options)
	}
	if out == nil {
		return nil, t.err()
	}
	out.At = time.Now()
	if out.nzb != "" {
		r.mu.Lock()
		if r.nzbOf == nil || len(r.nzbOf) >= 1000 {
			r.nzbOf = map[string]string{}
		}
		r.nzbOf[out.URL] = out.nzb
		r.mu.Unlock()
	}
	rec.Chosen, rec.Provider = out.Release, out.Provider
	slog.Info("resolved", "movie", name, "version", versionName, "release", out.Release,
		"provider", out.Provider, "score", score, "took", time.Since(start).Round(time.Millisecond))
	return out, nil
}

// rankFound filters and ranks what was found and writes it in the record.
// It also returns every candidate, rejected ones included.
func (r *Resolver) rankFound(rec *Record, m Movie, v rank.Version, f found, only string, opts Options) ([]*option, []*rank.Candidate, error) {
	rec.Scraped, rec.Ranked, rec.Rejected, rec.TopPick = len(f.torrents)+len(f.nzbs), nil, nil, ""
	if f.err != nil {
		return nil, nil, f.err
	}
	if rec.Scraped == 0 {
		return nil, nil, errors.New("no releases found yet")
	}
	cands := make([]*rank.Candidate, 0, rec.Scraped)
	src := map[*rank.Candidate]scrape.Result{}
	for _, res := range dedupeTorrents(f.torrents) {
		// Filename/BingeGroup stay out of ranking: cli_debrid never sees
		// them for Torrentio results.
		cands = append(cands, &rank.Candidate{
			Release:   &rank.Release{Title: res.Title, Source: versionSource(v, res.Source), Scraper: scraperOf(res)},
			RawSizeGB: res.SizeGB, ScraperType: scraperTypeOf(res), SizePerFile: m.IsEpisode() && res.FileIdx != nil,
			File: res.Filename,
		})
		src[cands[len(cands)-1]] = res
	}
	for _, res := range f.nzbs {
		cands = append(cands, &rank.Candidate{
			Release:   &rank.Release{Title: res.Title, Source: versionSource(v, res.Source), Scraper: "newznab"},
			RawSizeGB: res.SizeGB, ScraperType: "Newznab", Protocol: "nzb",
		})
		src[cands[len(cands)-1]] = res
	}
	q := rank.FilterQuery{Title: m.Title, Year: m.Year, Runtime: m.Runtime, Genres: m.Genres, IMDbID: m.IMDbID}
	if m.IsEpisode() {
		q.Episode = &rank.EpisodeTarget{Season: m.Season, Episode: m.Episode, SeasonCounts: m.SeasonCounts,
			Anime: m.Anime, Absolute: m.Absolute}
	}
	ranked := rank.Pick(cands, q, v, r.Settings, preferredLanguage(v), m.OriginalLanguage)
	var bonus map[string]float64
	if opts.Allow != nil || opts.Fits != nil || len(opts.Exclude) > 0 {
		if len(ranked) > 0 {
			rec.TopPick = ranked[0].Title
		}
		ranked, bonus = r.narrow(ranked, opts)
	}
	kept := map[*rank.Candidate]bool{}
	for _, c := range ranked {
		kept[c] = true
	}
	options := pairUp(ranked, src)
	var dropped []*rank.Candidate
	for _, c := range cands {
		if c.Reason == "" && !kept[c] {
			dropped = append(dropped, c)
		}
	}
	addSpares(options, dropped, src)
	if rec.Pinned != "" && only == "" {
		options, rec.PinFound = first(options, rec.Pinned)
	}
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
		return nil, cands, errors.New("no release passes the Version's filters")
	}
	if only != "" {
		options = slices.DeleteFunc(options, func(o *option) bool { return !o.named(only) })
		if len(options) == 0 {
			return nil, cands, fmt.Errorf("release %q is no longer offered", only)
		}
	}
	return options, cands, nil
}

// rejectedWhy counts the reasons releases were turned down, most first.
func rejectedWhy(rs []Rejected) string {
	n := map[string]int{}
	for _, r := range rs {
		why := r.Reason
		if i := strings.IndexAny(why, "(:"); i > 0 {
			why = strings.TrimSpace(why[:i]) // "Size 0.3 GB (needs ...)" counts as "Size 0.3 GB"
		}
		n[why]++
	}
	var keys []string
	for k := range n {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int {
		if n[a] != n[b] {
			return n[b] - n[a]
		}
		return strings.Compare(a, b)
	})
	var out []string
	for _, k := range keys {
		out = append(out, fmt.Sprintf("%s ×%d", k, n[k]))
	}
	return strings.Join(out, "; ")
}

// logCandidates writes every release considered (debug): the kept ones in
// the order they will be tried, with score, and each turned-down one with
// its reason.
func logCandidates(name string, rec *Record) {
	for i, k := range rec.Ranked {
		slog.Debug("release kept", "movie", name, "try", i+1, "release", k.Title, "size_gb", fmt.Sprintf("%.2f", k.SizeGB),
			"score", fmt.Sprintf("%.1f", k.Score.Total), "parts", scoreParts(k.Score), "bonus", k.Bonus, "on", k.On)
	}
	for _, r := range rec.Rejected {
		slog.Debug("release turned down", "movie", name, "release", r.Title, "why", r.Reason)
	}
}

// scoreParts lists a score's non-zero parts, the largest first.
func scoreParts(b rank.Breakdown) string {
	parts := []struct {
		name string
		v    float64
	}{{"similarity", b.Similarity}, {"resolution", b.Resolution}, {"hdr", b.HDR}, {"size", b.Size}, {"bitrate", b.Bitrate},
		{"country", b.Country}, {"language", b.Language}, {"year", b.YearMatch}, {"preferred", b.PreferredFilter},
		{"content", b.ContentType}, {"language_code", b.LanguageCodePenalty}, {"foreign", b.ForeignLanguagePenalty},
		{"extra_audio", b.ExtraAudioBonus}, {"audio_description", b.AudioDescriptionPenalty}, {"scraper", b.ScraperPriority},
		{"version_scraper", b.VersionScraperPriority}, {"season", b.SeasonMatch}, {"episode", b.EpisodeMatch}, {"pack", b.Pack}}
	slices.SortStableFunc(parts, func(a, b struct {
		name string
		v    float64
	}) int {
		return cmp.Compare(math.Abs(b.v), math.Abs(a.v))
	})
	var out []string
	for _, p := range parts {
		if p.v != 0 {
			out = append(out, fmt.Sprintf("%s %+.1f", p.name, p.v))
		}
	}
	return strings.Join(out, ", ")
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
