package pms

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

func TestPosterStampOnlyOnPosters(t *testing.T) {
	s := &Server{PosterStamp: func() int64 { return 5 }}
	movie := &catalog.Movie{ID: 1, AddedAt: 100}
	episode := &catalog.Movie{ID: 2, AddedAt: 100, Show: &catalog.Show{ID: 3}, Number: 1}
	for _, c := range []struct{ got, want string }{
		{s.imageURL(movie, "thumb"), "/library/metadata/1/thumb/105"},
		{s.imageURL(movie, "art"), "/library/metadata/1/art/100"},
		{s.imageURL(episode, "thumb"), "/library/metadata/2/thumb/100"},
		{s.tvImage(3, "thumb", 100), "/library/metadata/3/thumb/105"},
		{(&Server{}).imageURL(movie, "thumb"), "/library/metadata/1/thumb/100"},
	} {
		if c.got != c.want {
			t.Errorf("%s, want %s", c.got, c.want)
		}
	}
}

// A season with a poster of its own keeps it: a service only has the show's.
func TestSeasonPosterIsNotTheShows(t *testing.T) {
	var got *catalog.Movie
	s := &Server{Images: func(_ context.Context, m *catalog.Movie, _ string) ([]byte, string, error) {
		got = m
		return []byte("x"), "image/jpeg", nil
	}}
	sh := &catalog.Show{TMDBID: 1396, IMDbID: "tt0903747", PosterPath: "/show.jpg"}
	for _, c := range []struct {
		name string
		se   *catalog.Season
		id   int
		path string
	}{
		{"show", nil, 1396, "/show.jpg"},
		{"season with a poster", &catalog.Season{Poster: "/s1.jpg"}, 0, "/s1.jpg"},
		{"season without", &catalog.Season{}, 1396, "/show.jpg"},
	} {
		s.tvImageFor(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), sh, c.se, "thumb")
		if got.TMDBID != c.id || got.PosterPath != c.path {
			t.Errorf("%s: id %d path %s", c.name, got.TMDBID, got.PosterPath)
		}
	}
}
