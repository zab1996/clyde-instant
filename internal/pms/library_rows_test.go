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

func TestConfiguredHomeRows(t *testing.T) {
	s := testServer()
	sh := &catalog.Show{ID: catalog.ShowKey(1396), TMDBID: 1396, Title: "Breaking Bad", AddedAt: 1}
	s.TV = fakeTV{sh}
	movie := s.Catalog.(*catalog.Catalog).Movie(1)
	s.LibraryRows = func(context.Context, string, string) []LibraryRow { return nil }
	built := 0
	s.HomeRows = func(_ context.Context, section, token string) []LibraryRow {
		built++
		if section == "tv" {
			return []LibraryRow{{ID: "cartoons", Title: "Cartoons", Kind: "genre", Shows: []*catalog.Show{sh}}}
		}
		return []LibraryRow{{ID: "continue", Kind: "continue"}, {ID: "trending", Title: "Hot Films", Kind: "trending", Movies: []*catalog.Movie{movie}}}
	}
	get := func(path string) string {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Body.String()
	}
	home := get("/hubs")
	hot, cartoons := strings.Index(home, `title="Hot Films"`), strings.Index(home, `title="Cartoons"`)
	if hot < 0 || cartoons < hot || strings.Contains(home, "Popular Shows") {
		t.Fatalf("Home should be the chosen rows, films first:\n%s", home)
	}
	if !strings.Contains(home, `hubIdentifier="home.trending"`) || !strings.Contains(home, `hubIdentifier="home.tv.cartoons"`) {
		t.Errorf("identifiers:\n%s", home)
	}
	if one := get("/hubs?identifier=home.tv.cartoons"); strings.Contains(one, "Hot Films") || !strings.Contains(one, "Cartoons") {
		t.Errorf("one row asked for:\n%s", one)
	}
	built = 0
	if get("/hubs?identifier=home.continue,home.ondeck"); built != 0 {
		t.Error("rows built for a request for Continue Watching")
	}
	// Its library does not show it, but "see all" from Home works.
	if all := get("/hubs/rows/tv/cartoons"); !strings.Contains(all, "Breaking Bad") {
		t.Errorf("see-all: %s", all)
	}
}

// The requests Plex Web, Plex HTPC and Plex for mobile make for Home, as seen
// in a real server's log.
func TestHomeAsPlexAppsAskForIt(t *testing.T) {
	s := testServer()
	sh := &catalog.Show{ID: catalog.ShowKey(1396), TMDBID: 1396, Title: "Breaking Bad", AddedAt: 1}
	s.TV = fakeTV{sh}
	movie := s.Catalog.(*catalog.Catalog).Movie(1)
	s.HomeRows = func(_ context.Context, section, _ string) []LibraryRow {
		if section == "tv" {
			return []LibraryRow{{ID: "cartoons", Title: "Cartoons", Kind: "genre", Shows: []*catalog.Show{sh}}}
		}
		return []LibraryRow{{ID: "horror", Title: "Highest Rated Horror", Kind: "genre", Movies: []*catalog.Movie{movie}}}
	}
	for path, want := range map[string]struct{ films, shows, cont bool }{
		"/hubs/promoted?contentDirectoryID=1&pinnedContentDirectoryID=1%2C2&excludeContinueWatching=1&count=12": {true, false, false},
		"/hubs/promoted?contentDirectoryID=2&pinnedContentDirectoryID=1%2C2&excludeContinueWatching=1&count=12": {false, true, false},
		"/hubs/promoted?contentDirectoryID=2,1&pinnedContentDirectoryID=2,1&excludeContinueWatching=1":          {true, true, false},
		"/hubs/promoted?contentDirectoryID=1&pinnedContentDirectoryID=1,2":                                      {true, false, true},
		"/hubs/promoted?contentDirectoryID=2&pinnedContentDirectoryID=1,2":                                      {false, true, false},
		"/hubs/promoted?contentDirectoryID=playlists":                                                           {false, false, true},
		"/hubs/promoted?count=20&includeGuids=1":                                                                {true, true, true},
		"/hubs":                                                                                                 {true, true, true},
		"/hubs/continueWatching?contentDirectoryID=1%2C2":                                                       {false, false, true},
		"/hubs/continueWatching?contentDirectoryID=2":                                                           {false, false, true},
		"/hubs/popularInLibraries?contentDirectoryID=1%2C2":                                                     {false, false, false},
	} {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		body := rec.Body.String()
		got := struct{ films, shows, cont bool }{strings.Contains(body, "Highest Rated Horror"), strings.Contains(body, "Cartoons"), strings.Contains(body, `title="Continue Watching"`)}
		if rec.Code != 200 || got != want {
			t.Errorf("%s: %d %+v, want %+v", path, rec.Code, got, want)
		}
	}
}
