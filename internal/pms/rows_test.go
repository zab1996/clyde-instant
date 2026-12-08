package pms

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

func TestConfiguredLibraryRows(t *testing.T) {
	s := testServer()
	sh := &catalog.Show{ID: catalog.ShowKey(1396), TMDBID: 1396, Title: "Breaking Bad", AddedAt: 1}
	s.TV = fakeTV{sh}
	movie := s.Catalog.(*catalog.Catalog).Movie(1)
	s.LibraryRows = func(_ context.Context, section, token string) []LibraryRow {
		if section == "tv" {
			return []LibraryRow{{ID: "cartoons", Title: "Cartoons", Kind: "genre", Shows: []*catalog.Show{sh}}}
		}
		return []LibraryRow{
			{ID: "continue", Title: "Continue Watching", Kind: "continue"},
			{ID: "horror", Title: "Horror Night", Kind: "genre", Movies: []*catalog.Movie{movie}},
			{ID: "empty", Title: "Nothing", Kind: "genre"},
		}
	}
	get := func(path string) string {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Body.String()
	}
	movies := get("/hubs/sections/1")
	if !strings.Contains(movies, `title="Horror Night"`) || strings.Contains(movies, `title="Nothing"`) || strings.Contains(movies, "Trending") {
		t.Fatalf("movies hubs should be the configured rows (empty ones dropped):\n%s", movies)
	}
	if tv := get("/hubs/sections/2"); !strings.Contains(tv, `key="/hubs/rows/tv/cartoons"`) {
		t.Fatalf("tv hubs: %s", tv)
	}
	if all := get("/hubs/rows/movies/horror"); !strings.Contains(all, "Night of the Living Dead") {
		t.Fatalf("see-all: %s", all)
	}
}
