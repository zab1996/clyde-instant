package subtitles

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/config"
	"golang.org/x/text/encoding/charmap"

	"github.com/zab1996/clyde-instant/internal/lang"
)

const srt = "1\n00:00:01,000 --> 00:00:02,000\nHello\n\n2\n00:00:03,000 --> 00:00:04,000\nThere\n\n3\n00:00:05,000 --> 00:00:06,000\nCafé\n"

type fakeProvider struct {
	name     string
	cands    []Candidate
	searches int
	fetches  *int
}

func (f *fakeProvider) Name() string { return f.name }
func (f *fakeProvider) Search(_ context.Context, _ Query, l lang.Language) ([]Candidate, error) {
	f.searches++
	var out []Candidate
	for _, c := range f.cands {
		if c.Lang.Code1 == l.Code1 {
			out = append(out, c)
		}
	}
	return out, nil
}

func cand(provider, release string, data []byte, err error, fetches *int) Candidate {
	en, _ := lang.Find("en")
	return Candidate{Provider: provider, Lang: en, Release: release, fetch: func(context.Context) ([]byte, error) {
		*fetches++
		return data, err
	}}
}

func TestRankPrefersTheSameRelease(t *testing.T) {
	en, _ := lang.Find("en")
	cs := []Candidate{
		{Release: "Dune.Part.Two.2024.720p.HDTV.x264-OTHER", Lang: en, Downloads: 90000},
		{Release: "Dune.Part.Two.2024.1080p.WEB-DL.DDP5.1.H.264-FLUX", Lang: en, Downloads: 10},
		{Release: "Dune.Part.Two.2024.1080p.BluRay.x264-SPARKS", Lang: en, Downloads: 10, HI: true},
	}
	rank(cs, "Dune.Part.Two.2024.1080p.BluRay.x264-SPARKS", "avoid")
	if !strings.Contains(cs[0].Release, "SPARKS") {
		t.Fatalf("first = %s, want the exact release even with SDH avoided", cs[0].Release)
	}
	rank(cs, "Dune.Part.Two.2024.2160p.AMZN.WEB-DL.DDP5.1-FLUX", "")
	if !strings.Contains(cs[0].Release, "FLUX") {
		t.Fatalf("first = %s, want the same group and source", cs[0].Release)
	}
}

func TestNormalizeZipAndCodePage(t *testing.T) {
	latin, _ := charmap.Windows1252.NewEncoder().String(srt)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("Show.S01E01.srt")
	w.Write([]byte("1\n00:00:01,000 --> 00:00:02,000\nwrong episode\n\n2\n00:00:03,000 --> 00:00:04,000\nx\n\n3\n00:00:05,000 --> 00:00:06,000\ny\n"))
	w, _ = zw.Create("Show.S01E02.srt")
	w.Write([]byte(latin))
	zw.Close()
	out, err := normalize(buf.Bytes(), "fr", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "Café") || strings.Contains(string(out), "wrong") {
		t.Fatalf("got %q", out)
	}
	if _, err := normalize([]byte("<html>captcha</html>"), "en", 0, 0); err == nil {
		t.Fatal("an HTML page must not pass as a subtitle")
	}
}

func TestVTTBecomesSRT(t *testing.T) {
	vtt := "WEBVTT\n\n00:01.000 --> 00:02.000 align:start\nOne\n\n00:03.000 --> 00:04.000\nTwo\n\n01:00:05.500 --> 01:00:06.000\nThree\n"
	out, err := normalize([]byte(vtt), "en", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "00:00:01,000 --> 00:00:02,000\nOne") || !strings.Contains(string(out), "3\n01:00:05,500") {
		t.Fatalf("got %q", out)
	}
}

func newService(t *testing.T, ps ...Provider) *Service {
	t.Helper()
	return &Service{Dir: t.TempDir(), overrides: ps, Settings: func() config.Subtitles {
		return config.Subtitles{Auto: true, APIKey: "k", Languages: []string{"en"}}
	}}
}

// OpenSubtitles out of downloads: the next provider's subtitle is used, and
// once saved the title is not downloaded again.
func TestFetchFallsBackAndKeepsTheFile(t *testing.T) {
	fetches := 0
	os1 := &fakeProvider{name: "OpenSubtitles", cands: []Candidate{cand("OpenSubtitles", "Movie.2020.1080p.BluRay.x264-GRP", nil, errQuota, &fetches)}}
	sdl := &fakeProvider{name: "SubDL", cands: []Candidate{cand("SubDL", "Movie.2020.720p.WEB-DL-XYZ", []byte(srt), nil, &fetches)}}
	s := newService(t, os1, sdl)
	q := Query{IMDbID: "tt1", Title: "Movie", Year: 2020, Release: "Movie.2020.1080p.BluRay.x264-GRP"}
	got, err := s.Fetch(context.Background(), q, nil)
	if err != nil || len(got) != 1 || got[0].Provider != "SubDL" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if raw, _ := os.ReadFile(got[0].Path); !strings.Contains(string(raw), "Café") {
		t.Fatalf("saved file = %q", raw)
	}
	before := fetches
	got, _ = s.Fetch(context.Background(), q, nil)
	if fetches != before || len(got) != 1 {
		t.Fatalf("downloaded again (%d -> %d)", before, fetches)
	}
	if os1.searches != 1 {
		t.Fatalf("searched %d times, want 1", os1.searches)
	}
}

func TestEmbeddedLanguageIsSkipped(t *testing.T) {
	fetches := 0
	p := &fakeProvider{name: "SubDL", cands: []Candidate{cand("SubDL", "x", []byte(srt), nil, &fetches)}}
	s := newService(t, p)
	got, _ := s.Fetch(context.Background(), Query{IMDbID: "tt1", Release: "r"}, []string{"eng"})
	if len(got) != 0 || p.searches != 0 {
		t.Fatalf("got %v after %d searches: the release already has English", got, p.searches)
	}
}

func TestOpenSubtitlesAPI(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/file.srt" && r.Header.Get("Api-Key") != "KEY" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/subtitles":
			if r.URL.Query().Get("parent_imdb_id") != "903747" || r.URL.Query().Get("season_number") != "1" {
				t.Errorf("query %s", r.URL.RawQuery)
			}
			w.Write([]byte(`{"data":[{"id":"1","attributes":{"language":"en","download_count":5,"release":"Breaking.Bad.S01E02.720p",
				"files":[{"file_id":77,"file_name":"a.srt"}],"feature_details":{"season_number":1,"episode_number":2}}},
				{"id":"2","attributes":{"language":"en","release":"wrong","files":[{"file_id":78}],"feature_details":{"season_number":1,"episode_number":3}}}]}`))
		case r.URL.Path == "/download":
			var body map[string]int64
			json.NewDecoder(r.Body).Decode(&body)
			if body["file_id"] != 77 {
				t.Errorf("download of %v", body)
			}
			w.Write([]byte(`{"link":"` + srv.URL + `/file.srt","remaining":4}`))
		case r.URL.Path == "/file.srt":
			w.Write([]byte(srt))
		}
	}))
	defer srv.Close()
	o := &OpenSubtitles{Key: "KEY", Base: srv.URL}
	en, _ := lang.Find("en")
	cs, err := o.Search(context.Background(), Query{IMDbID: "tt0903747", Season: 1, Episode: 2}, en)
	if err != nil || len(cs) != 1 {
		t.Fatalf("got %+v, %v (the other episode must be dropped)", cs, err)
	}
	data, err := cs[0].fetch(context.Background())
	if err != nil || !strings.Contains(string(data), "Hello") {
		t.Fatalf("download: %q, %v", data, err)
	}
}

func TestSubDLAPI(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/subtitles" {
			if r.URL.Query().Get("languages") != "EN" || r.URL.Query().Get("type") != "movie" {
				t.Errorf("query %s", r.URL.RawQuery)
			}
			w.Write([]byte(`{"status":true,"subtitles":[{"release_name":"Inception.2010.1080p","url":"/subtitle/1.zip","language":"EN","lang":"english"}]}`))
			return
		}
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		f, _ := zw.Create("x.srt")
		f.Write([]byte(srt))
		zw.Close()
		w.Write(buf.Bytes())
	}))
	defer srv.Close()
	s := &SubDL{Key: "k", Base: srv.URL + "/api/v1", Download: srv.URL}
	en, _ := lang.Find("en")
	cs, err := s.Search(context.Background(), Query{IMDbID: "tt1375666"}, en)
	if err != nil || len(cs) != 1 {
		t.Fatalf("got %+v, %v", cs, err)
	}
	raw, err := cs[0].fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := normalize(raw, "en", 0, 0); err != nil || !strings.Contains(string(out), "Hello") {
		t.Fatalf("normalize: %q %v", out, err)
	}
}

// numbered offers subtitles only for one season/episode, like a site that
// numbers a show by TheTVDB's order.
type numbered struct {
	season, episode int
	asked           [][2]int
	fetches         *int
}

func (n *numbered) Name() string { return "Numbered" }
func (n *numbered) Search(_ context.Context, q Query, _ lang.Language) ([]Candidate, error) {
	n.asked = append(n.asked, [2]int{q.Season, q.Episode})
	if q.Season != n.season || q.Episode != n.episode {
		return nil, nil
	}
	return []Candidate{cand("Numbered", "Solo.Leveling.S02E03.1080p.WEB", []byte(srt), nil, n.fetches)}, nil
}

// Solo Leveling: TMDB S01E15 is S02E03 on TheTVDB and the subtitle sites.
// Anime tries TheTVDB's numbers first; other shows fall back to them, and
// the file is still saved under TMDB's numbers.
func TestSubtitlesUseTheTVDBOrder(t *testing.T) {
	for _, anime := range []bool{true, false} {
		fetches := 0
		p := &numbered{season: 2, episode: 3, fetches: &fetches}
		s := newService(t, p)
		q := Query{IMDbID: "tt21209876", Title: "Solo Leveling", Season: 1, Episode: 15,
			AltSeason: 2, AltEpisode: 3, AltFirst: anime, Release: "Solo.Leveling.S01E15.1080p"}
		got, err := s.Fetch(context.Background(), q, nil)
		if err != nil || len(got) != 1 {
			t.Fatalf("anime=%v: got %+v, %v (asked %v)", anime, got, err, p.asked)
		}
		want := [][2]int{{2, 3}}
		if !anime {
			want = [][2]int{{1, 15}, {2, 3}}
		}
		if fmt.Sprint(p.asked) != fmt.Sprint(want) {
			t.Errorf("anime=%v: asked %v, want %v", anime, p.asked, want)
		}
		if !strings.Contains(got[0].Path, "_s01e15") {
			t.Errorf("saved at %s, want under TMDB's s01e15", got[0].Path)
		}
		if cached := s.Cached(Query{IMDbID: q.IMDbID, Season: 1, Episode: 15}); len(cached) != 1 {
			t.Errorf("anime=%v: saved subtitle not found again: %+v", anime, cached)
		}
	}
}

// Found names what a search found and Fetch would download, without
// downloading; once saved for the release it is no longer pending.
func TestFoundListsSearchedLanguagesUntilDownloaded(t *testing.T) {
	fetches := 0
	p := &fakeProvider{name: "SubDL", cands: []Candidate{cand("SubDL", "x", []byte(srt), nil, &fetches)}}
	s := newService(t, p)
	q := Query{IMDbID: "tt1", Title: "Movie", Release: "r"}
	if got := s.Found(q, nil); len(got) != 0 {
		t.Fatalf("found %v before any search", got)
	}
	s.Search(context.Background(), q, nil)
	got := s.Found(q, nil)
	if len(got) != 1 || got[0].Code1 != "en" || fetches != 0 {
		t.Fatalf("found %v after searching (%d downloads)", got, fetches)
	}
	if _, err := s.Fetch(context.Background(), q, nil); err != nil {
		t.Fatal(err)
	}
	if got := s.Found(q, nil); len(got) != 0 {
		t.Fatalf("still pending after the download: %v", got)
	}
}

// A provider that hands out no downloads (opensubtitles.org without VIP)
// must not make players list a language they then never get (Stormy,
// 2026-12-12: English listed, nothing happened).
func TestFoundSkipsProvidersThatWillNotDownload(t *testing.T) {
	fetches := 0
	blocked := false
	c := cand("OpenSubtitles", "x", nil, ErrVIPOnly, &fetches)
	c.blocked = func() bool { return blocked }
	s := newService(t, &fakeProvider{name: "OpenSubtitles", cands: []Candidate{c}})
	q := Query{IMDbID: "tt1", Title: "Movie", Release: "r"}
	s.Search(context.Background(), q, nil)
	if got := s.Found(q, nil); len(got) != 1 {
		t.Fatalf("before any refusal: found %v", got)
	}
	blocked = true
	if got := s.Found(q, nil); len(got) != 0 {
		t.Fatalf("listed %v from a provider that sends no subtitles", got)
	}
	if !errors.Is(ErrVIPOnly, errQuota) {
		t.Fatal("a VIP notice must let the next provider be tried")
	}
}
