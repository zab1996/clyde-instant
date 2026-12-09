package library

import (
	"context"
	"fmt"
	"testing"

	"github.com/zab1996/clyde-instant/internal/config"
)

// An MDBList row shows the list's films in Movies and its series in TV.
func TestMDBListRowSplitsFilmsAndSeries(t *testing.T) {
	l := testLibrary(func(path string) (string, error) {
		switch path {
		case "/movie/10":
			return `{"id":10,"title":"Film","imdb_id":"tt10","release_date":"2020-01-01","release_dates":{"results":[]}}`, nil
		case "/tv/20":
			return `{"id":20,"name":"Show","external_ids":{"imdb_id":"tt20"},"seasons":[{"season_number":1,"episode_count":1,"air_date":"2020-01-01"}]}`, nil
		}
		return "", fmt.Errorf("unexpected %s", path)
	})
	var asked []string
	l.MDBList = func(_ context.Context, path string) ([]int, []int, error) {
		asked = append(asked, path)
		return []int{10}, []int{20}, nil
	}
	ctx := context.Background()
	row := config.LibraryRow{Kind: "mdblist", List: "someone/picks"}
	movies := l.RowMovies(ctx, row, "US")
	shows := l.RowShows(ctx, row, "US")
	if len(movies) != 1 || movies[0].TMDBID != 10 {
		t.Fatalf("movies %+v", movies)
	}
	if len(shows) != 1 || shows[0].TMDBID != 20 {
		t.Fatalf("shows %+v", shows)
	}
	if len(asked) != 2 || asked[0] != "someone/picks" {
		t.Fatalf("asked %v", asked)
	}
	// A TMDB list with the same text is a different row.
	if rowKey(false, row, "US") == rowKey(false, config.LibraryRow{Kind: "tmdb_list", List: "someone/picks"}, "US") {
		t.Error("MDBList and TMDB list rows share a cache key")
	}
}
