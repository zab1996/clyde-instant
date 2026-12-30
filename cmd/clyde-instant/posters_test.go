package main

import (
	"bytes"
	"context"
	stdimage "image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/lru"
)

func TestPosterAddress(t *testing.T) {
	const imdb, tmdb = "https://p.test/imdb/{imdb_id}.jpg?rs=imdb", "https://p.test/tmdb/{type}-{tmdb_id}.jpg"
	show := &catalog.Show{TMDBID: 1396, IMDbID: "tt0903747"}
	movie := &catalog.Movie{TMDBID: 278, IMDbID: "tt0111161"}
	for _, c := range []struct {
		name, pattern string
		m             *catalog.Movie
		want          string
	}{
		{"off", "", movie, ""},
		{"movie by imdb", imdb, movie, "https://p.test/imdb/tt0111161.jpg?rs=imdb"},
		{"movie by tmdb", tmdb, movie, "https://p.test/tmdb/movie-278.jpg"},
		{"show", tmdb, &catalog.Movie{TMDBID: 1396, Show: show}, "https://p.test/tmdb/series-1396.jpg"},
		{"episode still", tmdb, &catalog.Movie{TMDBID: 1396, Show: show, Season: 1, Number: 2}, ""},
		{"season poster", tmdb, &catalog.Movie{PosterPath: "/s1.jpg"}, ""},
		{"no imdb id", imdb, &catalog.Movie{TMDBID: 5}, ""},
	} {
		if got := posterAddress(c.pattern, c.m); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestServicePoster(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/1":
			var b bytes.Buffer
			_ = png.Encode(&b, stdimage.NewRGBA(stdimage.Rect(0, 0, 20, 30)))
			_, _ = w.Write(b.Bytes())
		case "/2":
			http.Redirect(w, r, "/1", http.StatusFound)
		default:
			http.Error(w, "down", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	cfg, err := config.Open(filepath.Join(t.TempDir(), "config.json"), func() config.Config { return config.Defaults(t.TempDir()) })
	if err != nil {
		t.Fatal(err)
	}
	od := &onDemand{cfg: cfg, imageCache: lru.New[image](1 << 20)}
	if od.posterStamp() != 0 {
		t.Error("a stamp without a service")
	}
	if err := cfg.Update(func(c *config.Config) error { c.PosterURL = srv.URL + "/{tmdb_id}"; return nil }); err != nil {
		t.Fatal(err)
	}
	if od.posterStamp() == 0 {
		t.Error("no stamp with a service: apps would keep the old posters")
	}
	get := func(id int) ([]byte, bool) { return od.servicePoster(context.Background(), &catalog.Movie{TMDBID: id}) }

	for range 2 { // the second from the cache
		data, ok := get(1)
		if !ok || http.DetectContentType(data) != "image/jpeg" {
			t.Fatalf("poster: ok=%v type=%s", ok, http.DetectContentType(data))
		}
	}
	for range 2 {
		if _, ok := get(2); ok {
			t.Error("a redirect to a plain poster was used")
		}
	}
	if n := hits.Load(); n != 2 {
		t.Errorf("%d requests for two titles", n)
	}
	before := od.posterStamp()
	for id := 3; id < 5; id++ { // one or two broken titles do not stop the rest
		get(id)
	}
	if od.posterPause.Load() != 0 {
		t.Fatal("paused after two failures")
	}
	for id := 5; id < 9; id++ { // the third in a row does
		if _, ok := get(id); ok {
			t.Error("poster from a failing service")
		}
	}
	if n := hits.Load(); n != 5 {
		t.Errorf("%d requests, want 5: a failing service was asked again", n)
	}
	if od.posterStamp() != before {
		t.Error("the stamp changed during the pause: apps would fetch plain posters again")
	}
	od.posterPause.Store(time.Now().Unix() - 1)
	if od.posterStamp() == before {
		t.Error("the stamp did not change after the pause: apps would keep the plain posters")
	}
}

// A big library asks for hundreds of posters at once: they wait their turn,
// and waiting is not taken for a failing service.
func TestServicePosterBurst(t *testing.T) {
	var pic bytes.Buffer
	_ = png.Encode(&pic, stdimage.NewRGBA(stdimage.Rect(0, 0, 20, 30)))
	var now, most atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := now.Add(1)
		defer now.Add(-1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(5 * time.Millisecond)
		_, _ = w.Write(pic.Bytes())
	}))
	defer srv.Close()
	cfg, err := config.Open(filepath.Join(t.TempDir(), "config.json"), func() config.Config {
		c := config.Defaults(t.TempDir())
		c.PosterURL = srv.URL + "/{tmdb_id}"
		return c
	})
	if err != nil {
		t.Fatal(err)
	}
	od := &onDemand{cfg: cfg, imageCache: lru.New[image](1 << 20)}
	var wg sync.WaitGroup
	for id := 1; id <= 200; id++ {
		wg.Go(func() {
			if _, ok := od.servicePoster(context.Background(), &catalog.Movie{TMDBID: id}); !ok {
				t.Errorf("no poster for %d", id)
			}
		})
	}
	wg.Wait()
	if n := most.Load(); n > int32(cap(posterSlots)) {
		t.Errorf("%d requests at once", n)
	}
}
