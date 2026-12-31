package library

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// tvState caches shows and their seasons' episodes, built from TMDB on
// first use (keys encode the TMDB ids, so any can be rebuilt).
type tvState struct {
	mu       sync.Mutex
	shows    map[int]cachedShow     // by TMDB id
	episodes map[int]cachedEpisodes // by season key
	rows     map[string]cachedRow
	fetching map[int]chan struct{} // season key -> in-flight fetch
}

// tvTTL is how long a show and its episodes are kept before they are looked
// up again: an airing show gains episodes while the server runs. The TMDB
// client's disk cache decides how often TMDB itself is asked.
const tvTTL = time.Hour

// retryAfter is when a failed refresh is tried again.
const retryAfter = 5 * time.Minute

type cachedShow struct {
	show *catalog.Show
	at   time.Time
}

type cachedEpisodes struct {
	list []*catalog.Movie
	at   time.Time
	next time.Time // when the next episode of the season airs; zero: none known
}

// aired reports whether an episode (or a season's first) dated day has aired,
// and when it airs: its show's air time when TheTVDB knows it, else the start
// of the day in the owner's time zone.
func (l *Library) aired(ctx context.Context, s *catalog.Show, day string, now time.Time) (bool, time.Time) {
	if day == "" {
		return false, time.Time{}
	}
	// Only an air time within a day of now decides anything: older days have
	// aired whatever the time, later ones have not.
	if near := now.In(l.now().Location()); l.AirTimes != nil &&
		day >= near.AddDate(0, 0, -1).Format("2006-01-02") && day <= near.AddDate(0, 0, 1).Format("2006-01-02") {
		if at, ok := l.AirTimes(ctx, s.TVDBID).At(day); ok {
			return !now.Before(at), at
		}
	}
	at, err := time.ParseInLocation("2006-01-02", day, l.now().Location())
	if err != nil {
		return false, time.Time{}
	}
	return !now.Before(at), at
}

func (l *Library) tv() *tvState {
	l.tvOnce.Do(func() {
		l.tvs = &tvState{shows: map[int]cachedShow{}, episodes: map[int]cachedEpisodes{},
			rows: map[string]cachedRow{}, fetching: map[int]chan struct{}{}}
	})
	return l.tvs
}

// Show returns a series by TMDB id, looking it up when it is not known or
// its details are old. The old ones are kept when TMDB cannot be asked.
func (l *Library) Show(ctx context.Context, tmdbID int) *catalog.Show {
	tv := l.tv()
	tv.mu.Lock()
	known := tv.shows[tmdbID]
	tv.mu.Unlock()
	if known.show != nil && time.Since(known.at) < tvTTL {
		return known.show
	}
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	t, err := l.TMDB.Show(lctx, tmdbID)
	if err != nil {
		slog.Warn("tmdb show lookup failed", "tmdb", tmdbID, "err", err)
		if known.show != nil {
			tv.mu.Lock()
			tv.shows[tmdbID] = cachedShow{known.show, time.Now().Add(retryAfter - tvTTL)}
			tv.mu.Unlock()
		}
		return known.show
	}
	s := &catalog.Show{ID: catalog.ShowKey(t.ID), TMDBID: t.ID, IMDbID: t.ExternalIDs.IMDbID, TVDBID: t.ExternalIDs.TVDBID,
		Title: t.Name, Year: t.Year(), Summary: t.Overview, Released: t.FirstAirDate, Genres: t.GenreNames(),
		OriginalLanguage: t.OriginalLanguage, PosterPath: t.PosterPath, ArtPath: t.BackdropPath,
		Runtime: t.Runtime(), AddedAt: catalog.StableAdded(t.FirstAirDate), ContentRating: t.Certification()}
	s.Cast = castOf(t.Credits)
	for _, c := range t.CreatedBy {
		s.Creators = append(s.Creators, c.Name)
	}
	if e := t.LastEpisodeToAir; e != nil {
		s.LastAired, s.LastAiredSeason, s.LastAiredEpisode = e.AirDate, e.SeasonNumber, e.EpisodeNumber
	}
	if len(t.Networks) > 0 {
		s.Studio = t.Networks[0].Name
	}
	for _, g := range s.Genres {
		if g == "Animation" && t.OriginalLanguage == "ja" {
			s.Anime = true
		}
	}
	now := time.Now()
	for _, se := range t.Seasons {
		if se.SeasonNumber < 1 || se.EpisodeCount == 0 {
			continue
		}
		if ok, _ := l.aired(lctx, s, se.AirDate, now); !ok {
			continue
		}
		title := se.Name
		if title == "" {
			title = fmt.Sprintf("Season %d", se.SeasonNumber)
		}
		s.Seasons = append(s.Seasons, &catalog.Season{ID: catalog.SeasonKey(t.ID, se.SeasonNumber), Show: s,
			Number: se.SeasonNumber, Title: title, Summary: se.Overview, AirDate: se.AirDate,
			Poster: se.PosterPath, Episodes: se.EpisodeCount})
	}
	tv.mu.Lock()
	if other := tv.shows[tmdbID]; other.show != known.show {
		s = other.show // looked up meanwhile by another request
	} else {
		tv.shows[tmdbID] = cachedShow{s, time.Now()}
	}
	tv.mu.Unlock()
	return s
}

// Episodes returns a season's aired episodes as playable items, looked up
// when not known or old. An episode that has a release keeps its item: it
// may be playing.
func (l *Library) Episodes(ctx context.Context, s *catalog.Show, season int) []*catalog.Movie {
	tv := l.tv()
	key := catalog.SeasonKey(s.TMDBID, season)
	var known cachedEpisodes
	for {
		tv.mu.Lock()
		known = tv.episodes[key]
		if known.list != nil && time.Since(known.at) < tvTTL && (known.next.IsZero() || time.Now().Before(known.next)) {
			tv.mu.Unlock()
			return known.list
		}
		wait, busy := tv.fetching[key]
		if !busy {
			tv.fetching[key] = make(chan struct{})
		}
		tv.mu.Unlock()
		if !busy {
			break
		}
		select {
		case <-wait:
		case <-ctx.Done():
			return nil
		}
	}
	eps, next := l.fetchEpisodes(ctx, s, season)
	at := time.Now()
	if eps == nil {
		eps, at, next = known.list, at.Add(retryAfter-tvTTL), time.Time{}
	} else {
		playing := map[int]*catalog.Movie{}
		for _, m := range known.list {
			if m.StreamURL() != "" {
				playing[m.ID] = m
			}
		}
		for i, m := range eps {
			if old := playing[m.ID]; old != nil {
				eps[i] = old
			}
		}
	}
	tv.mu.Lock()
	if eps != nil {
		tv.episodes[key] = cachedEpisodes{eps, at, next}
	}
	close(tv.fetching[key])
	delete(tv.fetching, key)
	tv.mu.Unlock()
	return eps
}

// fetchEpisodes looks a season's aired episodes up, and when the next one airs.
func (l *Library) fetchEpisodes(ctx context.Context, s *catalog.Show, season int) ([]*catalog.Movie, time.Time) {
	// Detached: someone leaving the page must not waste the lookup.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	t, err := l.TMDB.Season(ctx, s.TMDBID, season)
	if err != nil {
		slog.Warn("tmdb season lookup failed", "show", s.Title, "season", season, "err", err)
		return nil, time.Time{}
	}
	now := time.Now()
	var out []*catalog.Movie
	var next time.Time
	for _, e := range t.Episodes {
		ok, at := l.aired(ctx, s, e.AirDate, now)
		if !ok {
			if !at.IsZero() && (next.IsZero() || at.Before(next)) {
				next = at
			}
			continue
		}
		runtime := e.Runtime
		if runtime == 0 {
			runtime = s.Runtime
		}
		m := &catalog.Movie{ID: catalog.EpisodeKey(s.TMDBID, season, e.EpisodeNumber), TMDBID: s.TMDBID,
			IMDbID: s.IMDbID, Title: e.Name, Year: s.Year, Runtime: runtime, Summary: e.Overview,
			Released: e.AirDate, Genres: s.Genres, OriginalLanguage: s.OriginalLanguage, Studio: s.Studio,
			PosterPath: e.StillPath, ArtPath: s.ArtPath, AvailableFrom: e.AirDate, AddedAt: s.AddedAt,
			Show: s, Season: season, Number: e.EpisodeNumber, EpisodeTMDBID: e.ID}
		if m.Title == "" {
			m.Title = fmt.Sprintf("Episode %d", e.EpisodeNumber)
		}
		m.SetStream("", catalog.Placeholder(runtime))
		out = append(out, m)
	}
	return out, next
}

// Episode returns one episode by its key.
func (l *Library) Episode(ctx context.Context, id int) *catalog.Movie {
	kind, tmdbID, season, ep := catalog.ParseKey(id)
	if kind != catalog.KindEpisode {
		return nil
	}
	s := l.Show(ctx, tmdbID)
	if s == nil {
		return nil
	}
	for _, m := range l.Episodes(ctx, s, season) {
		if m.Number == ep {
			return m
		}
	}
	return nil
}

// Shows resolves TMDB ids to the series to show in Plex.
func (l *Library) Shows(ctx context.Context, ids []int) []*catalog.Show {
	var kept []*catalog.Show
	for _, s := range inParallel(ids, func(id int) *catalog.Show { return l.Show(ctx, id) }) {
		// Without an IMDb id nothing can be searched; without a season
		// nothing has aired.
		if s != nil && s.IMDbID != "" && len(s.Seasons) > 0 {
			kept = append(kept, s)
		}
	}
	return kept
}

// ShowRow returns a TV home row: "trending" or "popular".
func (l *Library) ShowRow(ctx context.Context, name string) []*catalog.Show {
	fetch := l.TMDB.TrendingTV
	if name == "popular" {
		fetch = l.TMDB.PopularTV
	} else if name != "trending" {
		return nil
	}
	return l.showRow(ctx, name, fetch)
}

// showRow is a cached row of series from fetch.
func (l *Library) showRow(ctx context.Context, name string, fetch func(context.Context) ([]int, error)) []*catalog.Show {
	tv := l.tv()
	tv.mu.Lock()
	cr, ok := tv.rows[name]
	tv.mu.Unlock()
	if !ok || time.Since(cr.at) > rowTTL {
		ids, err := fetch(ctx)
		if err != nil {
			slog.Warn("tv row refresh failed", "row", name, "err", err)
			if !ok {
				return nil
			}
		} else {
			cr = cachedRow{ids: ids, at: time.Now()}
			tv.mu.Lock()
			tv.rows[name] = cr
			tv.mu.Unlock()
		}
	}
	return l.Shows(ctx, cr.ids)
}

// AllShows is the TV library: trending then popular (the whole catalogue
// cannot be listed; search reaches the rest).
func (l *Library) AllShows(ctx context.Context) []*catalog.Show {
	seen := map[int]bool{}
	var out []*catalog.Show
	for _, row := range [][]*catalog.Show{l.ShowRow(ctx, "trending"), l.ShowRow(ctx, "popular")} {
		for _, s := range row {
			if !seen[s.ID] {
				seen[s.ID] = true
				out = append(out, s)
			}
		}
	}
	return out
}

// SearchShows finds series on TMDB by name.
func (l *Library) SearchShows(ctx context.Context, q string) []*catalog.Show {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil
	}
	ids, err := l.TMDB.SearchTV(ctx, q)
	if err != nil {
		slog.Warn("tmdb tv search failed", "query", q, "err", err)
		return nil
	}
	if len(ids) > 10 {
		ids = ids[:10]
	}
	return l.Shows(ctx, ids)
}
