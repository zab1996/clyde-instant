package main

import (
	"context"
	"strconv"

	"github.com/zab1996/clyde-instant/internal/pms"
)

// libraryRows are a library's enabled rows, in order, for one viewer: their
// own when they have any, else everyone's. viewer maps a token to its account.
func (od *onDemand) libraryRows(wl *watchlists, viewer func(context.Context, string) int64) func(ctx context.Context, section, token string) []pms.LibraryRow {
	return func(ctx context.Context, section, token string) []pms.LibraryRow {
		c := od.cfg.Get()
		lib := od.lib
		var out []pms.LibraryRow
		rows, _ := c.RowsForUser(section, strconv.FormatInt(viewer(ctx, token), 10))
		for _, r := range rows {
			if !r.Enabled {
				continue
			}
			row := pms.LibraryRow{ID: r.ID, Title: r.Title, Kind: r.Kind}
			switch {
			case r.Kind == "continue":
			case lib == nil:
				continue
			case r.Kind == "watchlist":
				movies, shows := wl.For(ctx, token)
				if section == "tv" {
					row.Shows = shows
				} else {
					row.Movies = movies
				}
			case section == "tv":
				row.Shows = lib.RowShows(ctx, r, c.RowRegion())
			default:
				row.Movies = lib.RowMovies(ctx, r, c.RowRegion())
			}
			out = append(out, row)
		}
		return out
	}
}
