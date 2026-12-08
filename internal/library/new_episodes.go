package library

import (
	"context"
	"sort"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// NewEpisodeWindow is how long after it aired an episode counts as new.
const NewEpisodeWindow = 30 * 24 * time.Hour

// NewEpisodes is the newest episode of each show (TMDB ids) that aired within
// NewEpisodeWindow and was not watched, newest first: what came out of the
// shows a viewer follows, weekly episodes and new seasons alike.
func (l *Library) NewEpisodes(ctx context.Context, shows []int, watched func(key int) bool) []*catalog.Movie {
	since := time.Now().Add(-NewEpisodeWindow).Format("2006-01-02")
	found := inParallel(shows, func(id int) *catalog.Movie {
		sh := l.Show(ctx, id)
		if sh == nil || sh.LastAired == "" || sh.LastAired < since || sh.LastAiredSeason < 1 {
			return nil
		}
		if watched(catalog.EpisodeKey(sh.TMDBID, sh.LastAiredSeason, sh.LastAiredEpisode)) {
			return nil
		}
		for _, m := range l.Episodes(ctx, sh, sh.LastAiredSeason) {
			if m.Number == sh.LastAiredEpisode {
				return m
			}
		}
		return nil // the season list is older than TMDB's latest: next time
	})
	var out []*catalog.Movie
	for _, m := range found {
		if m != nil {
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Show.LastAired > out[j].Show.LastAired })
	return out
}
