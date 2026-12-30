package main

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/pms"
	"github.com/zab1996/clyde-instant/internal/watch"
)

// libraryRows are a library's rows that are on, in order, for one viewer:
// their own when they have any, else everyone's. home: those on Plex's Home
// instead. viewer maps a token to its account.
func (od *onDemand) libraryRows(wl *watchlists, watched *watch.Store, viewer func(context.Context, string) int64, home bool) func(ctx context.Context, section, token string) []pms.LibraryRow {
	return func(ctx context.Context, section, token string) []pms.LibraryRow {
		c := od.cfg.Get()
		var out []pms.LibraryRow
		user := viewer(ctx, token)
		rows, _ := c.RowsForUser(section, strconv.FormatInt(user, 10))
		for _, r := range rows {
			if on := map[bool]bool{false: r.Enabled, true: r.OnHome(section)}[home]; !on {
				continue
			}
			row := pms.LibraryRow{ID: r.ID, Title: r.Title, Kind: r.Kind}
			if home && r.HomeTitle != "" {
				row.Title = r.HomeTitle
			}
			switch {
			case r.Kind == "continue":
			case r.Kind == "watchlist":
				movies, shows := wl.For(ctx, token)
				if section == "tv" {
					row.Shows = shows
				} else {
					row.Movies = movies
				}
			case r.Kind == "new_episodes":
				if section == "tv" && watched != nil {
					row.Movies = od.lib.NewEpisodes(ctx, followedShows(watched, user), func(key int) bool {
						return watched.Get(user, key).ViewCount > 0
					})
				}
			case section == "tv":
				row.Shows = od.lib.RowShows(ctx, r, c.RowRegion())
			default:
				row.Movies = od.lib.RowMovies(ctx, r, c.RowRegion())
			}
			out = append(out, row)
		}
		return out
	}
}

// followMax bounds the shows New Episodes looks at; followFor is how long
// after it was last watched a show still counts.
const (
	followMax = 60
	followFor = 365 * 24 * time.Hour
)

// followedShows are the shows (TMDB ids) a viewer watched or started, most
// recently watched first.
func followedShows(watched *watch.Store, user int64) []int {
	last := map[int]int64{}
	since := time.Now().Add(-followFor).Unix()
	for _, e := range append(watched.InProgress(user), watched.RecentlyWatched(user)...) {
		kind, tmdb, _, _ := catalog.ParseKey(e.Key)
		if kind == catalog.KindEpisode && e.LastViewedAt >= since && e.LastViewedAt > last[tmdb] {
			last[tmdb] = e.LastViewedAt
		}
	}
	ids := slices.Collect(maps.Keys(last))
	slices.SortFunc(ids, func(a, b int) int { return cmp.Compare(last[b], last[a]) })
	return ids[:min(len(ids), followMax)]
}
