package library

import (
	"context"
	"fmt"
	"testing"
	"time"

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

// Search leaves out films only in cinemas: they cannot be played.
func TestSearchHidesFilmsOnlyInCinemas(t *testing.T) {
	dates := func(typ int, day string) string {
		return fmt.Sprintf(`"release_dates":{"results":[{"iso_3166_1":"US","release_dates":[{"type":%d,"release_date":"%sT00:00:00.000Z"}]}]}`, typ, day)
	}
	l := testLibrary(func(path string) (string, error) {
		switch path {
		case "/search/movie":
			return `{"results":[{"id":1},{"id":2},{"id":3}],"total_pages":1}`, nil
		case "/movie/1": // out on digital
			return `{"id":1,"title":"Out","imdb_id":"tt1",` + dates(4, "2020-01-01") + `}`, nil
		case "/movie/2": // in cinemas since last week, nothing digital
			return `{"id":2,"title":"Cinemas","imdb_id":"tt2",` + dates(3, time.Now().AddDate(0, 0, -7).Format("2006-01-02")) + `}`, nil
		case "/movie/3": // TMDB has no dates
			return `{"id":3,"title":"Undated","imdb_id":"tt3"}`, nil
		}
		return "", fmt.Errorf("unexpected %s", path)
	})
	var titles []string
	for _, m := range l.Search(context.Background(), "x") {
		titles = append(titles, m.Title)
	}
	if fmt.Sprint(titles) != "[Out Undated]" {
		t.Fatalf("search found %v, want [Out Undated]", titles)
	}
}
