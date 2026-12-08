package library

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/tmdb"
)

// fakeTMDB answers TMDB's paths from a function.
type fakeTMDB func(path string) (string, error)

func (f fakeTMDB) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := f(strings.TrimPrefix(r.URL.Path, "/3"))
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func testLibrary(f fakeTMDB) *Library {
	c := tmdb.New("k")
	c.HTTP = &http.Client{Transport: f}
	return New(catalog.New(), c)
}

// An airing show gains episodes and seasons while the server runs.
func TestNewEpisodesAppearWithoutARestart(t *testing.T) {
	aired, down := 1, false
	l := testLibrary(func(path string) (string, error) {
		if down {
			return "", errors.New("offline")
		}
		if path == "/tv/5" {
			return fmt.Sprintf(`{"id":5,"name":"Show","external_ids":{"imdb_id":"tt5"},"seasons":[{"season_number":1,"episode_count":%d,"air_date":"2020-01-01"}]}`, aired), nil
		}
		var eps []string
		for n := 1; n <= aired; n++ {
			eps = append(eps, fmt.Sprintf(`{"episode_number":%d,"name":"E%d","air_date":"2020-01-01"}`, n, n))
		}
		return `{"episodes":[` + strings.Join(eps, ",") + `]}`, nil
	})
	ctx := context.Background()
	episodes := func() []*catalog.Movie { return l.Episodes(ctx, l.Show(ctx, 5), 1) }
	age := func() {
		for k, v := range l.tv().shows {
			v.at = v.at.Add(-tvTTL)
			l.tv().shows[k] = v
		}
		for k, v := range l.tv().episodes {
			v.at = v.at.Add(-tvTTL)
			l.tv().episodes[k] = v
		}
	}
	first := episodes()
	if len(first) != 1 {
		t.Fatalf("%d episodes, want 1", len(first))
	}
	first[0].SetStream("http://playing", first[0].Info())

	aired = 2
	if got := episodes(); len(got) != 1 {
		t.Fatalf("%d episodes before the hour is up, want the known one", len(got))
	}
	age()
	got := episodes()
	if len(got) != 2 {
		t.Fatalf("%d episodes after a new one aired, want 2", len(got))
	}
	if got[0] != first[0] {
		t.Error("the episode that is playing lost its release")
	}
	if n := l.Show(ctx, 5).Season(1).Episodes; n != 2 {
		t.Errorf("season lists %d episodes, want 2", n)
	}

	age()
	down = true
	if got := episodes(); len(got) != 2 {
		t.Errorf("TMDB offline: %d episodes, want the 2 known", len(got))
	}
}

type fakeList struct {
	ids []int
	err error
}

func (f *fakeList) Name() string                          { return "list" }
func (f *fakeList) Movies(context.Context) ([]int, error) { return f.ids, f.err }

func TestMyListSurvivesAFailedRefresh(t *testing.T) {
	l := testLibrary(func(path string) (string, error) {
		return fmt.Sprintf(`{"id":%s,"title":"M","imdb_id":"tt1"}`, strings.TrimPrefix(path, "/movie/")), nil
	})
	src := &fakeList{ids: []int{1, 2}}
	l.AddSource(src)
	ctx := context.Background()
	if n := len(l.Row(ctx, "mylist")); n != 2 {
		t.Fatalf("%d titles, want 2", n)
	}
	src.ids, src.err = nil, errors.New("plex.tv is down")
	cr := l.rows["mylist"]
	cr.at = time.Now().Add(-2 * listTTL)
	l.rows["mylist"] = cr
	if n := len(l.Row(ctx, "mylist")); n != 2 {
		t.Errorf("%d titles after a failed refresh, want the 2 from before", n)
	}
}

func TestHiddenTitlesAreNotPlayable(t *testing.T) {
	l := testLibrary(func(path string) (string, error) {
		id := strings.TrimPrefix(path, "/movie/")
		imdb := "tt" + id
		if id == "3" {
			imdb = ""
		}
		return fmt.Sprintf(`{"id":%s,"title":"M%s","imdb_id":%q}`, id, id, imdb), nil
	})
	l.Hide(2, true)
	ctx := context.Background()
	if got := l.Playable(ctx, []int{4, 3, 2, 1}); len(got) != 2 || got[0].TMDBID != 4 || got[1].TMDBID != 1 {
		t.Errorf("playable: %v, want 4 and 1 in that order", got)
	}
	if got := l.Movies(ctx, []int{2}); len(got) != 1 {
		t.Error("the web UI still lists hidden titles")
	}
}
