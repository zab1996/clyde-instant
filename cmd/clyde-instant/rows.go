package main

import (
	"context"

	"github.com/zab1996/clyde-instant/internal/pms"
)

// libraryRows are a library's enabled rows, in order, for one viewer.
func (od *onDemand) libraryRows(wl *watchlists) func(ctx context.Context, section, token string) []pms.LibraryRow {
	return func(ctx context.Context, section, token string) []pms.LibraryRow {
		c := od.cfg.Get()
		lib := od.lib
		var out []pms.LibraryRow
		for _, r := range c.RowsFor(section) {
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
