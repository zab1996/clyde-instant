package pms

import (
	"context"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/watch"
)

type fakeTV struct{ show *catalog.Show }

func (f fakeTV) Show(_ context.Context, id int) *catalog.Show {
	if id == f.show.TMDBID {
		return f.show
	}
	return nil
}
func (f fakeTV) Episodes(_ context.Context, s *catalog.Show, season int) []*catalog.Movie {
	var out []*catalog.Movie
	for e := 1; e <= 2; e++ {
		m := &catalog.Movie{ID: catalog.EpisodeKey(s.TMDBID, season, e), TMDBID: s.TMDBID, Title: "Ep " + strconv.Itoa(e),
			Show: s, Season: season, Number: e, AddedAt: 1, EpisodeTMDBID: 62000 + e}
		m.SetStream("", catalog.Placeholder(47))
		out = append(out, m)
	}
	return out
}
func (f fakeTV) ShowRow(context.Context, string) []*catalog.Show     { return []*catalog.Show{f.show} }
func (f fakeTV) AllShows(context.Context) []*catalog.Show            { return []*catalog.Show{f.show} }
func (f fakeTV) SearchShows(context.Context, string) []*catalog.Show { return []*catalog.Show{f.show} }

func TestTVBrowsing(t *testing.T) {
	sh := &catalog.Show{ID: catalog.ShowKey(1396), TMDBID: 1396, IMDbID: "tt0903747", Title: "Breaking Bad", Year: 2008,
		PosterPath: "/p.jpg", AddedAt: 1}
	for n := 1; n <= 2; n++ {
		sh.Seasons = append(sh.Seasons, &catalog.Season{ID: catalog.SeasonKey(1396, n), Show: sh, Number: n,
			Title: "Season " + strconv.Itoa(n), Episodes: 2})
	}
	s := testServer()
	s.TV = fakeTV{sh}
	s.Images = func(_ context.Context, m *catalog.Movie, kind string) ([]byte, string, error) {
		return []byte("img:" + m.PosterPath), "image/jpeg", nil
	}
	s.Resolve = func(_ context.Context, m *catalog.Movie) error {
		m.SetStream("http://127.0.0.1/x", m.Info())
		return nil
	}
	h := s.Handler()
	get := func(path string) string {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	check := func(body string, wants ...string) {
		t.Helper()
		for _, w := range wants {
			if !strings.Contains(body, w) {
				t.Errorf("missing %s in:\n%s", w, body)
			}
		}
	}
	check(get("/library/sections"), `type="show"`, `title="TV Shows"`)
	check(get("/library/sections/2/all"), `type="show"`, `title="Breaking Bad"`, `childCount="2"`, `leafCount="4"`)
	showKey := strconv.Itoa(sh.ID)
	check(get("/library/metadata/"+showKey), `type="show"`)
	check(get("/library/metadata/"+showKey+"/children"), `type="season"`, `index="2"`, `parentTitle="Breaking Bad"`)
	seasonKey := strconv.Itoa(catalog.SeasonKey(1396, 2))
	check(get("/library/metadata/"+seasonKey+"/children"), `type="episode"`, `grandparentTitle="Breaking Bad"`,
		`parentIndex="2"`, `index="2"`, `grandparentRatingKey="`+showKey+`"`, `librarySectionID="2"`)
	if n := strings.Count(get("/library/metadata/"+showKey+"/allLeaves"), `type="episode"`); n != 4 {
		t.Errorf("allLeaves: %d episodes", n)
	}
	check(get("/hubs/search?query=breaking"), `hubIdentifier="show"`)

	post := func(path string) string {
		req := httptest.NewRequest("POST", path, nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	q := post("/playQueues?type=video&uri=server%3A%2F%2Fx%2Fcom.plexapp.plugins.library%2Flibrary%2Fmetadata%2F" + showKey)
	check(q, `playQueueTotalCount="2"`, `title="Ep 1"`, `title="Ep 2"`,
		`playQueueSelectedMetadataItemID="`+strconv.Itoa(catalog.EpisodeKey(1396, 1, 1))+`"`)
	ep2 := strconv.Itoa(catalog.EpisodeKey(1396, 1, 2))
	q = post("/playQueues?type=video&uri=server%3A%2F%2Fx%2Fcom.plexapp.plugins.library%2Flibrary%2Fmetadata%2F" + ep2)
	check(q, `playQueueTotalCount="1"`, `playQueueSelectedMetadataItemID="`+ep2+`"`)

	// Roku: uri is the show, key the episode Play was pressed on.
	s2e2 := strconv.Itoa(catalog.EpisodeKey(1396, 2, 2))
	showURI := "uri=server%3A%2F%2Fx%2Fcom.plexapp.plugins.library%2Flibrary%2Fmetadata%2F" + showKey
	q = post("/playQueues?type=video&continuous=1&key=%2Flibrary%2Fmetadata%2F" + s2e2 + "&" + showURI)
	check(q, `playQueueSelectedMetadataItemID="`+s2e2+`"`)
	// A key from another show is ignored.
	other := strconv.Itoa(catalog.EpisodeKey(999, 2, 2))
	q = post("/playQueues?type=video&key=%2Flibrary%2Fmetadata%2F" + other + "&" + showURI)
	check(q, `playQueueSelectedMetadataItemID="`+strconv.Itoa(catalog.EpisodeKey(1396, 1, 1))+`"`)

	// Posters go through the photo transcoder.
	req := httptest.NewRequest("GET", "/photo/:/transcode?url=%2Flibrary%2Fmetadata%2F"+showKey+"%2Fthumb%2F1&X-Plex-Token=t", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "img:/p.jpg" {
		t.Errorf("show poster: %d %q", rec.Code, rec.Body.String())
	}
	check(get("/hubs"), `Trending Shows`)
}

func TestContinueWatching(t *testing.T) {
	sh := &catalog.Show{ID: catalog.ShowKey(1396), TMDBID: 1396, Title: "Breaking Bad", AddedAt: 1}
	for n := 1; n <= 2; n++ {
		sh.Seasons = append(sh.Seasons, &catalog.Season{ID: catalog.SeasonKey(1396, n), Show: sh, Number: n, Episodes: 2})
	}
	s := testServer()
	s.TV = fakeTV{sh}
	w, err := watch.Open(t.TempDir()+"/watch.json", 0)
	if err != nil {
		t.Fatal(err)
	}
	s.Watch = w
	s.Viewer = func(_ context.Context, token string) int64 {
		if token == "other" {
			return 2
		}
		return 1
	}
	h := s.Handler()
	token := "t"
	get := func(path string) string {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", token)
		req.Header.Set("X-Plex-Client-Identifier", "c1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	// The movie half-watched, then S01E02 finished.
	get("/:/timeline?ratingKey=1&state=playing&time=60000&duration=120021")
	e12 := catalog.EpisodeKey(1396, 1, 2)
	get("/:/timeline?ratingKey=" + strconv.Itoa(e12) + "&state=stopped&time=2700000&duration=2820000")
	cw := get("/hubs/home/continueWatching")
	if !strings.Contains(cw, `title="Night of the Living Dead"`) || !strings.Contains(cw, `viewOffset="60000"`) {
		t.Errorf("movie not resumable:\n%s", cw)
	}
	// Next after S01E02 is S02E01 (season 1 has two episodes).
	if !strings.Contains(cw, `ratingKey="`+strconv.Itoa(catalog.EpisodeKey(1396, 2, 1))+`"`) {
		t.Errorf("next episode missing:\n%s", cw)
	}
	show := get("/library/metadata/" + strconv.Itoa(sh.ID) + "?includeChildren=1&includeOnDeck=1")
	for _, want := range []string{`<Children size="2">`, `type="season"`, `<OnDeck>`, `viewedLeafCount="1"`} {
		if !strings.Contains(show, want) {
			t.Errorf("show page lacks %s:\n%s", want, show)
		}
	}
	// Another viewer has their own (empty) history.
	token = "other"
	if cw := get("/hubs/home/continueWatching"); strings.Contains(cw, "viewOffset") || strings.Contains(cw, "<Video") {
		t.Errorf("viewer 2 sees viewer 1's Continue Watching:\n%s", cw)
	}
	token = "t"
	// Mark the whole show unwatched.
	get("/:/unscrobble?key=" + strconv.Itoa(sh.ID) + "&identifier=com.plexapp.plugins.library")
	if w.Get(1, e12).ViewCount != 0 {
		t.Error("unscrobble of a show did not reach its episodes")
	}
}

func TestSectionContinueRows(t *testing.T) {
	sh := &catalog.Show{ID: catalog.ShowKey(1396), TMDBID: 1396, Title: "Breaking Bad", AddedAt: 1}
	sh.Seasons = []*catalog.Season{{ID: catalog.SeasonKey(1396, 1), Show: sh, Number: 1, Episodes: 2}}
	s := testServer()
	s.TV = fakeTV{sh}
	s.Watch, _ = watch.Open(t.TempDir()+"/watch.json", 0)
	s.Watch.Progress(0, 1, 60000, 120021, 0, "stopped")
	s.Watch.Progress(0, catalog.EpisodeKey(1396, 1, 1), 600000, 2820000, 0, "stopped")
	h := s.Handler()
	get := func(path string) string {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	movies, tv := get("/hubs/sections/1"), get("/hubs/sections/2")
	if !strings.Contains(movies, `hubIdentifier="movie.inprogress"`) || !strings.Contains(movies, `title="Night of the Living Dead"`) {
		t.Errorf("movies section lacks Continue Watching:\n%s", movies)
	}
	if !strings.Contains(tv, `hubIdentifier="tv.inprogress"`) || !strings.Contains(tv, `type="episode"`) || strings.Contains(tv, "Night of the Living Dead") {
		t.Errorf("TV section Continue Watching wrong:\n%s", tv)
	}
}

// Each viewer sees their own watchlist: movies in Movies, shows in TV Shows.
func TestWatchlistRowsPerViewer(t *testing.T) {
	sh := &catalog.Show{ID: catalog.ShowKey(1396), TMDBID: 1396, Title: "Breaking Bad", Year: 2008, AddedAt: 1}
	sh.Seasons = []*catalog.Season{{ID: catalog.SeasonKey(1396, 1), Show: sh, Number: 1, Title: "Season 1", Episodes: 7}}
	s := testServer()
	s.TV = fakeTV{sh}
	asked := map[string]int{}
	s.Watchlist = func(_ context.Context, token string) ([]*catalog.Movie, []*catalog.Show) {
		asked[token]++
		if token == "alice" {
			return []*catalog.Movie{s.Catalog.(*catalog.Catalog).Movie(1)}, []*catalog.Show{sh}
		}
		return nil, nil
	}
	h := s.Handler()
	get := func(path, tok string) string {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	movies := get("/hubs/sections/1", "alice")
	if !strings.Contains(movies, `title="Your Watchlist"`) || !strings.Contains(movies, "Night of the Living Dead") {
		t.Fatalf("Movies hubs lack Alice's watchlist:\n%s", movies)
	}
	tv := get("/hubs/sections/2", "alice")
	if !strings.Contains(tv, `hubIdentifier="tv.watchlist"`) || !strings.Contains(tv, "Breaking Bad") {
		t.Fatalf("TV hubs lack Alice's watchlist:\n%s", tv)
	}
	if strings.Contains(get("/hubs/sections/1", "bob"), "Your Watchlist") {
		t.Fatal("Bob's empty watchlist should show no row")
	}
	if all := get("/hubs/watchlist/shows", "alice"); !strings.Contains(all, "Breaking Bad") {
		t.Fatalf("see-all list: %s", all)
	}
	if asked["alice"] == 0 || asked["bob"] == 0 {
		t.Fatalf("each viewer's own token must be used: %v", asked)
	}
}

// Plezy builds Continue Watching from /hubs?identifier=home.continue,home.ondeck
// and lists every item it gets: the other Home rows must stay out.
func TestHubsIdentifierFilter(t *testing.T) {
	s := testServer()
	w, err := watch.Open(t.TempDir()+"/watch.json", 0)
	if err != nil {
		t.Fatal(err)
	}
	s.Watch = w
	h := s.Handler()
	get := func(path string) string {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	all := get("/hubs")
	if !strings.Contains(all, `hubIdentifier="home.movies.recent"`) {
		t.Fatalf("test needs a Recently Added row:\n%s", all)
	}
	for _, path := range []string{"/hubs?identifier=home.continue,home.ondeck&count=20", "/hubs/continueWatching"} {
		got := get(path)
		if !strings.Contains(got, `hubIdentifier="home.continue"`) || strings.Contains(got, "home.movies.recent") ||
			strings.Contains(got, "<Video") {
			t.Errorf("%s: want only an empty Continue Watching:\n%s", path, got)
		}
	}
	if !strings.Contains(get("/media/providers"), `key="/hubs/promoted" type="promoted"`) {
		t.Error("providers lack the promoted feature: Plex Web would not ask for Home's rows")
	}
	if !strings.Contains(get("/media/providers"), `type="continuewatching"`) {
		t.Error("providers lack the continuewatching feature")
	}
}
