// Package library is Clyde Instant's catalogue: the whole of TMDB, with a movie
// created the first time anything asks for it, plus the titles pinned in
// catalog.json and the ones the owner's lists bring in.
package library

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/tmdb"
	"github.com/zab1996/clyde-instant/internal/tvdb"
)

// RemoteBase offsets ratingKeys of TMDB-created movies so they never collide
// with catalogue ids: ratingKey = RemoteBase + TMDB id.
const RemoteBase = 10_000_000

// EarlyDays is how long before its digital release date a film is shown:
// releases often come out the day before.
const EarlyDays = 1

const (
	rowTTL       = time.Hour
	listTTL      = 5 * time.Minute // My List follows watchlists closely
	fetchWorkers = 8
)

// ListSource is a content source feeding "My List" (watchlists, Trakt,
// MDBList...). It returns TMDB movie ids.
type ListSource interface {
	Name() string
	Movies(ctx context.Context) ([]int, error)
}

type Library struct {
	Base *catalog.Catalog
	TMDB *tmdb.Client

	// AirTimes says when a series airs (TheTVDB), so an episode shows from
	// its air time rather than its day; optional.
	AirTimes func(ctx context.Context, tvdbID int) tvdb.Airs

	// Zone is where "today" is (the owner's time zone); time.Local when nil.
	Zone func() *time.Location

	// MDBList reads a public MDBList list; mdblist.Items when nil.
	MDBList func(ctx context.Context, path string) (movies, shows []int, err error)

	// OnChange is called after pins or hides change, to persist them.
	OnChange func(pinned, hidden []int)

	mu     sync.Mutex
	movies map[int]*catalog.Movie // by TMDB id
	rows   map[string]cachedRow
	hidden map[int]bool
	pinned []int // TMDB ids, newest first

	sources []ListSource

	tvOnce sync.Once
	tvs    *tvState
}

// SourceNames lists the names of the lists feeding My List.
func (l *Library) SourceNames() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, s := range l.sources {
		out = append(out, s.Name())
	}
	return out
}

// AddSource adds a list that feeds My List.
func (l *Library) AddSource(s ListSource) {
	l.mu.Lock()
	l.sources = append(l.sources, s)
	l.mu.Unlock()
}

type cachedRow struct {
	ids []int
	at  time.Time
}

func New(base *catalog.Catalog, t *tmdb.Client) *Library {
	return &Library{Base: base, TMDB: t, movies: map[int]*catalog.Movie{}, rows: map[string]cachedRow{}, hidden: map[int]bool{}}
}

// Hide keeps a TMDB title out of rows and search (the web UI's "hide").
func (l *Library) Hide(tmdbID int, hidden bool) {
	l.mu.Lock()
	if hidden {
		l.hidden[tmdbID] = true
	} else {
		delete(l.hidden, tmdbID)
	}
	l.mu.Unlock()
	l.changed()
}

// Pin puts a TMDB title in the library's Recently Added row.
func (l *Library) Pin(tmdbID int, pinned bool) {
	l.mu.Lock()
	out := []int{}
	if pinned {
		out = append(out, tmdbID)
	}
	for _, id := range l.pinned {
		if id != tmdbID {
			out = append(out, id)
		}
	}
	l.pinned = out
	l.mu.Unlock()
	l.changed()
}

// Load sets pins and hides without calling OnChange (startup).
func (l *Library) Load(pinned, hidden []int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pinned = append([]int(nil), pinned...)
	l.hidden = map[int]bool{}
	for _, id := range hidden {
		l.hidden[id] = true
	}
}

// State returns the pinned (newest first) and hidden TMDB ids.
func (l *Library) State() (pinned, hidden []int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	pinned = append(pinned, l.pinned...)
	for id := range l.hidden {
		hidden = append(hidden, id)
	}
	return pinned, hidden
}

// IsPinned / IsHidden report a TMDB title's state.
func (l *Library) IsPinned(tmdbID int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, id := range l.pinned {
		if id == tmdbID {
			return true
		}
	}
	return false
}

func (l *Library) IsHidden(tmdbID int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.hidden[tmdbID]
}

// Movies resolves TMDB ids to movies (hidden ones included), for the web UI.
func (l *Library) Movies(ctx context.Context, ids []int) []*catalog.Movie {
	var out []*catalog.Movie
	for _, m := range inParallel(ids, func(id int) *catalog.Movie { return l.byTMDB(ctx, id) }) {
		if m != nil {
			out = append(out, m)
		}
	}
	return out
}

// Playable resolves TMDB ids to the movies to show in Plex: hidden titles
// and ones nothing can be searched for are left out.
func (l *Library) Playable(ctx context.Context, ids []int) []*catalog.Movie { return l.many(ctx, ids) }

// inParallel runs fetch for every id, a few at a time, keeping the order.
func inParallel[T any](ids []int, fetch func(id int) T) []T {
	out := make([]T, len(ids))
	sem := make(chan struct{}, fetchWorkers)
	var wg sync.WaitGroup
	for i, id := range ids {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			out[i] = fetch(id)
		})
	}
	wg.Wait()
	return out
}

func (l *Library) changed() {
	if l.OnChange != nil {
		l.OnChange(l.State())
	}
}

// byTMDB returns the movie for a TMDB id, fetching its details the first
// time. Movies are complete before anyone else can see them.
func (l *Library) byTMDB(ctx context.Context, id int) *catalog.Movie {
	for _, m := range l.Base.Movies {
		if m.TMDBID == id {
			return m
		}
	}
	l.mu.Lock()
	m := l.movies[id]
	l.mu.Unlock()
	if m != nil {
		return m
	}
	// Detached: someone leaving the page must not waste the lookup.
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	t, err := l.TMDB.Movie(lctx, id)
	if err != nil {
		slog.Warn("tmdb lookup failed", "tmdb", id, "err", err)
		return nil
	}
	m = FromTMDB(RemoteBase+id, t)
	l.mu.Lock()
	if existing := l.movies[id]; existing != nil {
		m = existing
	} else {
		l.movies[id] = m
	}
	l.mu.Unlock()
	return m
}

// FromTMDB builds a remote catalogue movie from TMDB details.
func FromTMDB(id int, t *tmdb.Movie) *catalog.Movie {
	m := &catalog.Movie{ID: id, TMDBID: t.ID, IMDbID: t.IMDbID, Title: t.Title, Year: t.Year(),
		Runtime: t.Runtime, Summary: t.Overview, Tagline: t.Tagline, Released: t.ReleaseDate,
		Genres: t.GenreNames(), OriginalLanguage: t.OriginalLanguage, PosterPath: t.PosterPath,
		ArtPath: t.BackdropPath, AvailableFrom: t.AvailableFrom(), AddedAt: catalog.StableAdded(t.ReleaseDate),
		ContentRating: t.Certification()}
	if len(t.ProductionCompanies) > 0 {
		m.Studio = t.ProductionCompanies[0].Name
	}
	m.Cast = castOf(t.Credits)
	m.Directors = t.Credits.People("Director")
	m.Writers = t.Credits.People("Screenplay", "Writer", "Story")
	m.SetStream("", catalog.Placeholder(m.Runtime))
	return m
}

// many resolves TMDB ids to movies in parallel, keeping order and skipping
// hidden or unknown titles and ones without an IMDb id (nothing to search).
func (l *Library) many(ctx context.Context, ids []int) []*catalog.Movie {
	var shown []int
	l.mu.Lock()
	for _, id := range ids {
		if !l.hidden[id] {
			shown = append(shown, id)
		}
	}
	l.mu.Unlock()
	var kept []*catalog.Movie
	for _, m := range inParallel(shown, func(id int) *catalog.Movie { return l.byTMDB(ctx, id) }) {
		if m != nil && (!m.Remote() || m.IMDbID != "") {
			kept = append(kept, m)
		}
	}
	return kept
}

func (l *Library) Get(ctx context.Context, id int) *catalog.Movie {
	if kind, _, _, _ := catalog.ParseKey(id); kind == catalog.KindEpisode {
		return l.Episode(ctx, id)
	} else if kind != catalog.KindOther {
		return nil
	}
	if id >= RemoteBase {
		return l.byTMDB(ctx, id-RemoteBase)
	}
	return l.Base.Movie(id)
}

func (l *Library) row(ctx context.Context, name string, fetch func(context.Context) ([]int, error)) []*catalog.Movie {
	l.mu.Lock()
	cr, ok := l.rows[name]
	l.mu.Unlock()
	ttl := rowTTL
	if name == "mylist" {
		ttl = listTTL
	}
	if !ok || time.Since(cr.at) > ttl {
		ids, err := fetch(ctx)
		if err != nil {
			slog.Warn("row refresh failed", "row", name, "err", err)
			if !ok {
				return nil
			}
		} else {
			cr = cachedRow{ids: ids, at: time.Now()}
			l.mu.Lock()
			l.rows[name] = cr
			l.mu.Unlock()
		}
	}
	movies := l.many(ctx, cr.ids)
	if name == "trending" || name == "popular" || strings.HasPrefix(name, "row:") {
		// TMDB's charts include films only in theatres (or not out at all);
		// there is nothing to stream until a digital/physical release, though
		// releases often appear the day before.
		until := l.now().AddDate(0, 0, EarlyDays).Format("2006-01-02")
		kept := movies[:0]
		for _, m := range movies {
			if m.AvailableFrom != "" && m.AvailableFrom <= until {
				kept = append(kept, m)
			}
		}
		movies = kept
	}
	return movies
}

func (l *Library) myList(ctx context.Context) ([]int, error) {
	var ids []int
	seen := map[int]bool{}
	l.mu.Lock()
	srcs := append([]ListSource(nil), l.sources...)
	l.mu.Unlock()
	var errs []error
	for _, s := range srcs {
		got, err := s.Movies(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.Name(), err))
			continue
		}
		for _, id := range got {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	if len(errs) > 0 && len(errs) == len(srcs) {
		return nil, errors.Join(errs...) // keeps the list shown until now
	}
	for _, err := range errs {
		slog.Warn("list source failed", "err", err)
	}
	return ids, nil
}

func (l *Library) Row(ctx context.Context, name string) []*catalog.Movie {
	switch name {
	case "recent":
		l.mu.Lock()
		pinned := append([]int(nil), l.pinned...)
		l.mu.Unlock()
		return append(l.many(ctx, pinned), l.Base.Movies...)
	case "trending":
		return l.row(ctx, name, l.TMDB.Trending)
	case "popular":
		return l.row(ctx, name, l.TMDB.Popular)
	case "mylist":
		return l.row(ctx, name, l.myList)
	}
	return nil
}

// All is the Movies library: pinned titles, then the owner's lists, then
// trending. The whole catalogue cannot be listed; search reaches the rest.
func (l *Library) All(ctx context.Context) []*catalog.Movie {
	seen := map[int]bool{}
	var out []*catalog.Movie
	for _, row := range [][]*catalog.Movie{l.Row(ctx, "recent"), l.Row(ctx, "mylist"), l.Row(ctx, "trending")} {
		for _, m := range row {
			if !seen[m.ID] {
				seen[m.ID] = true
				out = append(out, m)
			}
		}
	}
	return out
}

func (l *Library) Search(ctx context.Context, q string) []*catalog.Movie {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil
	}
	ids, err := l.TMDB.Search(ctx, q)
	if err != nil {
		slog.Warn("tmdb search failed", "query", q, "err", err)
		return l.Base.Search(ctx, q)
	}
	// Films only in cinemas cannot be played (every copy is a recording):
	// nothing shows that nobody can play.
	found := l.many(ctx, ids)
	kept := found[:0]
	for _, m := range found {
		if l.Released(m) {
			kept = append(kept, m)
		}
	}
	return kept
}

// Released reports whether a film can be streamed or bought by now (a day
// early, see EarlyDays). Films without TMDB dates count as released.
func (l *Library) Released(m *catalog.Movie) bool {
	return m.AvailableFrom == "" || m.AvailableFrom <= l.now().AddDate(0, 0, EarlyDays).Format("2006-01-02")
}

// now is the time in the owner's time zone.
func (l *Library) now() time.Time {
	if l.Zone != nil {
		return time.Now().In(l.Zone())
	}
	return time.Now()
}

// maxCast is how many cast members the details page lists, as Plex does.
const maxCast = 20

func castOf(c tmdb.Credits) []catalog.Person {
	var out []catalog.Person
	for _, p := range c.Cast {
		if len(out) == maxCast {
			break
		}
		out = append(out, catalog.Person{Name: p.Name, Role: p.Character, Photo: p.ProfilePath})
	}
	return out
}
