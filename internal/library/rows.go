package library

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/tmdb"
)

// rowKey identifies a row's TMDB query, so rows asking the same thing share
// one cached answer (an hour) whatever they are called.
func rowKey(tv bool, r config.LibraryRow, region string) string {
	return fmt.Sprintf("row:%t:%s:%d:%d:%d:%d:%s:%d:%s:%s", tv, r.Kind, r.Genre, r.Provider, r.YearFrom, r.YearTo, r.Sort, r.MinVotes, r.List, region)
}

// fetchFor turns a row into its TMDB query; nil for kinds that are not
// TMDB rows (continue, watchlist...).
func (l *Library) fetchFor(tv bool, r config.LibraryRow, region string) func(context.Context) ([]int, error) {
	d := tmdb.Discover{TV: tv, Genre: r.Genre, Provider: r.Provider, Region: region, YearFrom: r.YearFrom, YearTo: r.YearTo,
		Sort: r.Sort, MinVotes: r.MinVotes}
	media := map[bool]string{true: "tv", false: "movie"}[tv]
	list := func(path string) func(context.Context) ([]int, error) {
		return func(ctx context.Context) ([]int, error) { return l.TMDB.IDs(ctx, tv, path, url.Values{}) }
	}
	switch r.Kind {
	case "trending":
		return list("/trending/" + media + "/week")
	case "popular":
		return list("/" + media + "/popular")
	case "top_rated":
		return list("/" + media + "/top_rated")
	case "airing_today":
		if tv {
			return list("/tv/airing_today")
		}
	case "on_the_air":
		if tv {
			return list("/tv/on_the_air")
		}
	case "new_digital":
		if !tv {
			d.Sort, d.DigitalSince = "", time.Now().AddDate(0, -3, 0).Format("2006-01-02")
			d.OnlyReleasedUntil = time.Now().AddDate(0, 0, EarlyDays).Format("2006-01-02")
			d.MinVotes = 20
			return func(ctx context.Context) ([]int, error) { return l.TMDB.DiscoverIDs(ctx, d) }
		}
	case "genre", "provider", "decade", "discover":
		return func(ctx context.Context) ([]int, error) { return l.TMDB.DiscoverIDs(ctx, d) }
	case "tmdb_list":
		return func(ctx context.Context) ([]int, error) {
			movies, shows, err := l.TMDB.ListItems(ctx, r.List)
			if tv {
				return shows, err
			}
			return movies, err
		}
	}
	return nil
}

// RowMovies are a Movies row's titles (TMDB kinds; nil otherwise).
func (l *Library) RowMovies(ctx context.Context, r config.LibraryRow, region string) []*catalog.Movie {
	switch r.Kind {
	case "mylist", "recent":
		return l.Row(ctx, r.Kind)
	}
	fetch := l.fetchFor(false, r, region)
	if fetch == nil {
		return nil
	}
	return l.row(ctx, rowKey(false, r, region), fetch)
}

// RowShows are a TV Shows row's series (TMDB kinds; nil otherwise).
func (l *Library) RowShows(ctx context.Context, r config.LibraryRow, region string) []*catalog.Show {
	fetch := l.fetchFor(true, r, region)
	if fetch == nil {
		return nil
	}
	return l.showRow(ctx, rowKey(true, r, region), fetch)
}
