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
	shows    map[int]*catalog.Show    // by TMDB id
	episodes map[int][]*catalog.Movie // by season key
	rows     map[string]cachedRow
	fetching map[int]chan struct{} // season key -> in-flight fetch
}

func (l *Library) tv() *tvState {
	l.tvOnce.Do(func() {
		l.tvs = &tvState{shows: map[int]*catalog.Show{}, episodes: map[int][]*catalog.Movie{},
			rows: map[string]cachedRow{}, fetching: map[int]chan struct{}{}}
	})
	return l.tvs
}

// Show returns a series by TMDB id, fetching it the first time.
func (l *Library) Show(ctx context.Context, tmdbID int) *catalog.Show {
	tv := l.tv()
	tv.mu.Lock()
	s := tv.shows[tmdbID]
	tv.mu.Unlock()
	if s != nil {
		return s
	}
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	t, err := l.TMDB.Show(lctx, tmdbID)
	if err != nil {
		slog.Warn("tmdb show lookup failed", "tmdb", tmdbID, "err", err)
		return nil
	}
	s = &catalog.Show{ID: catalog.ShowKey(t.ID), TMDBID: t.ID, IMDbID: t.ExternalIDs.IMDbID, TVDBID: t.ExternalIDs.TVDBID,
		Title: t.Name, Year: t.Year(), Summary: t.Overview, Released: t.FirstAirDate, Genres: t.GenreNames(),
		OriginalLanguage: t.OriginalLanguage, PosterPath: t.PosterPath, ArtPath: t.BackdropPath,
		Runtime: t.Runtime(), AddedAt: time.Now().Unix()}
	if len(t.Networks) > 0 {
		s.Studio = t.Networks[0].Name
	}
	for _, g := range s.Genres {
		if g == "Animation" && t.OriginalLanguage == "ja" {
			s.Anime = true
		}
	}
	today := time.Now().Format("2006-01-02")
	for _, se := range t.Seasons {
		if se.SeasonNumber < 1 || se.EpisodeCount == 0 || se.AirDate == "" || se.AirDate > today {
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
	if existing := tv.shows[tmdbID]; existing != nil {
		s = existing
	} else {
		tv.shows[tmdbID] = s
	}
	tv.mu.Unlock()
	return s
}

// Episodes returns a season's aired episodes as playable items, fetching
// the season from TMDB the first time.
func (l *Library) Episodes(ctx context.Context, s *catalog.Show, season int) []*catalog.Movie {
	tv := l.tv()
	key := catalog.SeasonKey(s.TMDBID, season)
	for {
		tv.mu.Lock()
		if eps, ok := tv.episodes[key]; ok {
			tv.mu.Unlock()
			return eps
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
	eps := l.fetchEpisodes(ctx, s, season)
	tv.mu.Lock()
	if eps != nil {
		tv.episodes[key] = eps
	}
	close(tv.fetching[key])
	delete(tv.fetching, key)
	tv.mu.Unlock()
	return eps
}

func (l *Library) fetchEpisodes(ctx context.Context, s *catalog.Show, season int) []*catalog.Movie {
	t, err := l.TMDB.Season(ctx, s.TMDBID, season)
	if err != nil {
		slog.Warn("tmdb season lookup failed", "show", s.Title, "season", season, "err", err)
		return nil
	}
	today := time.Now().Format("2006-01-02")
	var out []*catalog.Movie
	for _, e := range t.Episodes {
		if e.AirDate == "" || e.AirDate > today {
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
			Show: s, Season: season, Number: e.EpisodeNumber}
		if m.Title == "" {
			m.Title = fmt.Sprintf("Episode %d", e.EpisodeNumber)
		}
		m.SetStream("", catalog.Placeholder(runtime))
		out = append(out, m)
	}
	return out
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

func (l *Library) shows(ctx context.Context, ids []int) []*catalog.Show {
	out := make([]*catalog.Show, len(ids))
	sem := make(chan struct{}, fetchWorkers)
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i, id int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out[i] = l.Show(ctx, id)
		}(i, id)
	}
	wg.Wait()
	var kept []*catalog.Show
	for _, s := range out {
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
	return l.shows(ctx, cr.ids)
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
	return l.shows(ctx, ids)
}
