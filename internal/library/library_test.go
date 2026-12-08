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
	"github.com/zab1996/clyde-instant/internal/tvdb"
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

func TestNewEpisodes(t *testing.T) {
	day := func(d int) string { return time.Now().AddDate(0, 0, d).Format("2006-01-02") }
	shows := map[string]string{ // TMDB answer per show: the latest episode aired
		"1": `{"id":1,"name":"Weekly","seasons":[{"season_number":1,"episode_count":3,"air_date":"` + day(-20) + `"}],"last_episode_to_air":{"air_date":"` + day(-2) + `","season_number":1,"episode_number":3}}`,
		"2": `{"id":2,"name":"New season","seasons":[{"season_number":1,"episode_count":8,"air_date":"2020-01-01"},{"season_number":2,"episode_count":1,"air_date":"` + day(-5) + `"}],"last_episode_to_air":{"air_date":"` + day(-5) + `","season_number":2,"episode_number":1}}`,
		"3": `{"id":3,"name":"Ended","seasons":[{"season_number":1,"episode_count":2,"air_date":"2019-01-01"}],"last_episode_to_air":{"air_date":"2019-02-01","season_number":1,"episode_number":2}}`,
		"4": `{"id":4,"name":"Seen","seasons":[{"season_number":1,"episode_count":1,"air_date":"` + day(-3) + `"}],"last_episode_to_air":{"air_date":"` + day(-3) + `","season_number":1,"episode_number":1}}`,
	}
	l := testLibrary(func(path string) (string, error) {
		parts := strings.Split(strings.TrimPrefix(path, "/tv/"), "/")
		if len(parts) == 1 {
			return shows[parts[0]], nil
		}
		var eps []string // /tv/{id}/season/{n}: every episode up to today's
		for n := 1; n <= 8; n++ {
			eps = append(eps, fmt.Sprintf(`{"episode_number":%d,"air_date":"%s"}`, n, day(-1-n)))
		}
		return `{"episodes":[` + strings.Join(eps, ",") + `]}`, nil
	})
	seen := catalog.EpisodeKey(4, 1, 1)
	got := l.NewEpisodes(context.Background(), []int{3, 1, 4, 2}, func(key int) bool { return key == seen })
	var names []string
	for _, m := range got {
		names = append(names, m.DisplayTitle())
	}
	if want := "Weekly S01E03, New season S02E01"; strings.Join(names, ", ") != want {
		t.Errorf("got %v, want %s", names, want)
	}
}

// An episode shows from its air time when TheTVDB knows it, else from the start
// of its day; the season is looked up again when the next one airs.
func TestEpisodesShowFromTheirAirTime(t *testing.T) {
	in := func(d time.Duration) time.Time { return time.Now().Add(d) }
	soon := in(time.Hour)
	l := testLibrary(func(path string) (string, error) {
		if path == "/tv/7" {
			return `{"id":7,"name":"Show","external_ids":{"tvdb_id":70},"seasons":[{"season_number":1,"episode_count":2,"air_date":"2020-01-01"}]}`, nil
		}
		return fmt.Sprintf(`{"episodes":[{"episode_number":1,"air_date":"2020-01-01"},{"episode_number":2,"air_date":"%s"}]}`, soon.Format("2006-01-02")), nil
	})
	airsAt := soon // later today, or just after midnight
	l.AirTimes = func(_ context.Context, id int) tvdb.Airs {
		if id != 70 {
			t.Errorf("asked for series %d", id)
		}
		return tvdb.Airs{Clock: airsAt.Format("15:04"), Zone: time.Local}
	}
	ctx := context.Background()
	sh := l.Show(ctx, 7)
	if n := len(l.Episodes(ctx, sh, 1)); n != 1 {
		t.Fatalf("%d episodes before the second airs, want 1", n)
	}
	k := catalog.SeasonKey(7, 1)
	if next := l.tv().episodes[k].next; next.IsZero() || next.After(in(2*time.Hour)) {
		t.Errorf("next look-up at %v, want when it airs", next)
	}
	airsAt = in(-time.Minute) // the schedule moved: it has aired
	l.tv().episodes[k] = cachedEpisodes{l.tv().episodes[k].list, time.Now(), in(-time.Second)}
	if n := len(l.Episodes(ctx, sh, 1)); n != 2 && soon.Format("2006-01-02") == time.Now().Format("2006-01-02") {
		t.Errorf("%d episodes once it aired, want 2", n)
	}
}
