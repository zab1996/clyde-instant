package pms

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// /library/search, as Plezy and newer Plex apps ask it.
func TestLibrarySearch(t *testing.T) {
	s := testServer()
	s.TV = fakeTV{&catalog.Show{ID: 2000001, TMDBID: 1396, Title: "Breaking Bad", Year: 2008}}
	h := s.Handler()
	get := func(path, accept string) (int, string) {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", "t")
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	code, body := get("/library/search?query=night&limit=100&searchTypes=movies%2Ctv%2Cmusic&includeCollections=1", "application/json")
	if code != 200 {
		t.Fatalf("HTTP %d: %s", code, body)
	}
	var doc struct {
		MediaContainer struct {
			Size         int `json:"size"`
			SearchResult []struct {
				Score    float64 `json:"score"`
				Metadata struct {
					Title string `json:"title"`
					Type  string `json:"type"`
				} `json:"Metadata"`
			} `json:"SearchResult"`
		} `json:"MediaContainer"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("%v\n%s", err, body)
	}
	// (the fake TV source answers every query with its show)
	if mc := doc.MediaContainer; mc.Size != len(mc.SearchResult) || len(mc.SearchResult) == 0 ||
		mc.SearchResult[0].Metadata.Title != "Night of the Living Dead" || mc.SearchResult[0].Score <= 0 {
		t.Errorf("got %+v", mc)
	}
	_, body = get("/library/search?query=breaking&searchTypes=tv", "")
	if !strings.Contains(body, `<SearchResult score=`) || !strings.Contains(body, `title="Breaking Bad"`) {
		t.Errorf("tv search:\n%s", body)
	}
	if _, body = get("/library/search?query=night&searchTypes=tv", ""); strings.Contains(body, "Night of the Living Dead") {
		t.Error("a TV-only search lists movies")
	}
	for _, p := range []string{"/library/sections/1/sorts", "/library/sections/1/filters"} {
		if code, _ := get(p, ""); code != 200 {
			t.Errorf("%s: HTTP %d", p, code)
		}
	}
}

// What Plezy asks besides search: progress by POST, extras and related titles at
// the newer paths, and TMDB pictures to resize.
func TestPlezyRequests(t *testing.T) {
	h := testServer().Handler()
	do := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{"POST", "/:/timeline?ratingKey=1&key=%2Flibrary%2Fmetadata%2F1&state=playing&time=60000&duration=120021", 200},
		{"GET", "/hubs/metadata/1/related?count=10", 200},
		{"GET", "/library/metadata/1/extras", 200},
		{"GET", "/photo/:/transcode?width=480&height=720&url=https%3A%2F%2Fimage.tmdb.org%2Ft%2Fp%2Fw500%2Fx.jpg", 302},
		{"GET", "/photo/:/transcode?url=https%3A%2F%2Fevil.example%2Fx.jpg", 404},
	} {
		if rec := do(c.method, c.path); rec.Code != c.want {
			t.Errorf("%s %s: HTTP %d, want %d", c.method, c.path, rec.Code, c.want)
		}
	}
}

// The details page lists cast and crew as PMS does; library lists leave them out.
func TestDetailsHaveCast(t *testing.T) {
	s := testServer()
	m := s.Catalog.(*catalog.Catalog).Movie(1)
	m.Cast = []catalog.Person{{Name: "Tim Allen", Role: "Luther Krank", Photo: "/tim.jpg"}, {Name: "Jamie Lee Curtis"}}
	m.Directors, m.Writers = []string{"Joe Roth"}, []string{"Chris Columbus"}
	h := s.Handler()
	get := func(path string) string {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	details := get("/library/metadata/1")
	for _, want := range []string{`<Role id="1" filter="actor=1" tag="Tim Allen" role="Luther Krank" thumb="https://image.tmdb.org/t/p/w185/tim.jpg"`,
		`<Role id="2" filter="actor=2" tag="Jamie Lee Curtis"`, `<Director id="1" filter="director=1" tag="Joe Roth"`,
		`<Writer id="1" filter="writer=1" tag="Chris Columbus"`} {
		if !strings.Contains(details, want) {
			t.Errorf("details lack %s:\n%s", want, details)
		}
	}
	if list := get("/library/sections/1/all"); strings.Contains(list, "<Role") {
		t.Error("a library list carries the cast")
	}
}

// A MULTi release whose first (and default) track is a French dub: apps are
// told the track in the viewer's language is the one to play, unless the
// viewer picked another.
func TestAppsGetTheAudioInTheirLanguage(t *testing.T) {
	s := testServer()
	m := &catalog.Movie{ID: 1, Title: "Spider-Man: Brand New Day", Year: 2026, OriginalLanguage: "en"}
	m.SetStream("http://x/y", &catalog.MediaInfo{Container: "mkv", DurationMs: 1000, Streams: []catalog.Stream{
		{Index: 0, Type: 1, Codec: "h264"},
		{Index: 1, Type: 2, Codec: "eac3", Language: "fre", Title: "VFF", Default: true},
		{Index: 2, Type: 2, Codec: "dts", Language: "fre", Title: "VFQ"},
		{Index: 3, Type: 2, Codec: "dts", Language: "eng"},
	}})
	s.Catalog = catalog.New(m)
	s.AudioLanguage = func(context.Context) string { return "en" }
	h := s.Handler()
	selected := func() string {
		req := httptest.NewRequest("GET", "/library/metadata/1?X-Plex-Product=Plezy", nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		for _, l := range regexp.MustCompile(`<Stream [^>]*streamType="2"[^>]*>`).FindAllString(rec.Body.String(), -1) {
			if strings.Contains(l, `selected="1"`) {
				return regexp.MustCompile(`index="(\d+)"`).FindStringSubmatch(l)[1]
			}
		}
		return ""
	}
	if got := selected(); got != "3" {
		t.Fatalf("selected audio track %q, want the English one (3)", got)
	}
	// The viewer picks the French track in the player: that sticks.
	req := httptest.NewRequest("PUT", fmt.Sprintf("/library/parts/1?audioStreamID=%d", childID(m, 2)), nil)
	req.Header.Set("X-Plex-Token", "t")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if got := selected(); got != "1" {
		t.Errorf("after picking the French track: selected %q, want 1", got)
	}
}
