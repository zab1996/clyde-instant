package pms

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

var rokuHeaders = []string{"X-Plex-Product", "Plex for Roku", "X-Plex-Platform", "Roku"}

// Stormy, 0.1.3: the file's own English tracks still showed nothing on the
// Roku. Reading one out of a remote file means reading all of it, which
// took longer than the Roku waits. A subtitle in its language is downloaded
// instead, started by the decision, and given for the track's key.
func TestRokuFileSubtitleDownloadsLanguage(t *testing.T) {
	s := testServer()
	s.DirectPlayOnly = func() bool { return false } // Roku direct streams (HLS) need it off
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	m.SetStream("http://x/a.mkv", releaseInfo("eng"))
	s.Catalog = catalog.New(m)
	s.ExtractSubtitle = func(context.Context, string, int) ([]byte, error) {
		t.Error("whole file read though a subtitle could be downloaded")
		return nil, nil
	}
	path := filepath.Join(t.TempDir(), "en.srt")
	asked := make(chan string, 4)
	s.FetchSubtitleLanguage = func(_ context.Context, got *catalog.Movie, code string) bool {
		asked <- code
		os.WriteFile(path, []byte("1\n00:00:01,000 --> 00:00:02,500\nDownloaded\n"), 0o644)
		got.SetSidecars([]catalog.Sidecar{{Language: "en", Code2: "eng", Name: "English", Path: path}})
		return true
	}
	if rec := put(s, fmt.Sprintf("/library/parts/1?subtitleStreamID=%d", childID(m, 3)), "t", rokuHeaders...); rec.Code != 200 {
		t.Fatalf("pick: %d", rec.Code)
	}
	get(s, "/video/:/transcode/universal/decision?path=%2Flibrary%2Fmetadata%2F1&protocol=hls&directPlay=0&directStream=1&subtitles=auto&session=x", "t", rokuHeaders...)
	select {
	case code := <-asked:
		if code != "en" {
			t.Errorf("asked for %q", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the decision did not start a download")
	}
	rec := get(s, "/library/streams/103?format=webvtt", "t", rokuHeaders...)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Downloaded") {
		t.Errorf("%d %q", rec.Code, rec.Body.String())
	}
}

// Find Subs on Plex for Roku: GET /library/metadata/{id}/subtitles was a
// 404 and the app showed an error. It lists the search's results; a PUT
// of one's key downloads it and turns it on.
func TestSubtitleSearchAndPick(t *testing.T) {
	s := testServer()
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	m.SetStream("http://x/a.mkv", releaseInfo("eng"))
	s.Catalog = catalog.New(m)
	s.SearchSubtitles = func(_ context.Context, _ *catalog.Movie, code string) []SubtitleOffer {
		if code != "en" {
			t.Errorf("searched %q", code)
		}
		return []SubtitleOffer{
			{ID: "a", Provider: "SubDL", Release: "Film.2020.SDH", Language: "en", HI: true, Score: 80},
			{ID: "b", Provider: "Gestdown", Release: "Film.2020.1080p.WEB", Language: "en", Score: 90},
		}
	}
	path := filepath.Join(t.TempDir(), "en.srt")
	picked := make(chan string, 1)
	s.PickSubtitle = func(_ context.Context, got *catalog.Movie, id string) error {
		time.Sleep(50 * time.Millisecond) // still downloading when the app asks again
		os.WriteFile(path, []byte("1\n00:00:01,000 --> 00:00:02,500\nPicked\n"), 0o644)
		got.SetSidecars([]catalog.Sidecar{{Language: "en", Code2: "eng", Name: "English", Provider: "Gestdown", Path: path}})
		picked <- id
		return nil
	}
	rec := get(s, "/library/metadata/1/subtitles?hearingImpaired=0&language=en&title=Film.mkv", "t", rokuHeaders...)
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("search: %d", rec.Code)
	}
	rows := streamTags(body)
	if len(rows) != 2 || !strings.Contains(rows[0], `providerTitle="Gestdown"`) {
		t.Fatalf("not SDH first (hearingImpaired=0):\n%s", body)
	}
	key := regexp.MustCompile(`key="([^"]+)"`).FindStringSubmatch(rows[0])
	if key == nil {
		t.Fatalf("no key: %s", rows[0])
	}
	if rec := put(s, "/library/metadata/1/subtitles?key="+key[1], "t", rokuHeaders...); rec.Code != 200 || rec.Header().Get("X-Plex-Activity") == "" {
		t.Fatalf("pick: %d %v", rec.Code, rec.Header())
	}
	// Asked again at once: the answer waits for the download and has it on.
	body = get(s, "/library/metadata/1", "t", rokuHeaders...).Body.String()
	if id := <-picked; id != "b" {
		t.Errorf("picked %q", id)
	}
	on := ""
	for _, l := range streamTags(body) {
		if strings.Contains(l, `selected="1"`) {
			on = l
		}
	}
	if !strings.Contains(on, "SRT External") {
		t.Errorf("picked subtitle not on: %q\n%s", on, body)
	}
	// Another viewer's key, or an unknown one, picks nothing.
	if rec := put(s, "/library/metadata/1/subtitles?key=/library/streams/12345", "t", rokuHeaders...); rec.Code != 404 {
		t.Errorf("unknown key: %d", rec.Code)
	}
}

// Without a subtitle provider set up, the search is an empty list, not an
// error.
func TestSubtitleSearchNothing(t *testing.T) {
	s := testServer()
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	s.Catalog = catalog.New(m)
	rec := get(s, "/library/metadata/1/subtitles?language=en", "t", rokuHeaders...)
	if rec.Code != 200 || len(streamTags(rec.Body.String())) != 0 {
		t.Errorf("%d %s", rec.Code, rec.Body.String())
	}
}

// A track that takes long to get ready (read out of a remote file): the
// answer starts at once and stays open, so the player does not give up,
// then the cues follow. Tracks the Roku is not playing are not got ready.
func TestFileSubtitleKeptOpen(t *testing.T) {
	defer func(q, k time.Duration) { inFileQuiet, inFileKeepAlive = q, k }(inFileQuiet, inFileKeepAlive)
	inFileQuiet, inFileKeepAlive = 20*time.Millisecond, 20*time.Millisecond
	s := testServer()
	s.DirectPlayOnly = func() bool { return false }
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	m.SetStream("http://x/a.mkv", releaseInfo("eng", "spa"))
	s.Catalog = catalog.New(m)
	reads := make(chan int, 4)
	s.ExtractSubtitle = func(_ context.Context, _ string, index int) ([]byte, error) {
		reads <- index
		time.Sleep(150 * time.Millisecond)
		return []byte("1\n00:00:01,000 --> 00:00:02,500\nFrom the file\n"), nil
	}
	if rec := put(s, fmt.Sprintf("/library/parts/1?subtitleStreamID=%d", childID(m, 3)), "t", rokuHeaders...); rec.Code != 200 {
		t.Fatalf("pick: %d", rec.Code)
	}
	if rec := get(s, "/library/streams/104?format=webvtt", "t", rokuHeaders...); rec.Code != 204 {
		t.Errorf("Spanish, not playing: %d, want 204 at once", rec.Code)
	}
	rec := get(s, "/library/streams/103?format=webvtt", "t", rokuHeaders...)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.HasPrefix(body, "WEBVTT\n\n\n") || !strings.Contains(body, "00:00:01.000 --> 00:00:02.500\nFrom the file") ||
		strings.Count(body, "WEBVTT") != 1 {
		t.Errorf("%d %q", rec.Code, body)
	}
	if got := <-reads; got != 2 || len(reads) != 0 {
		t.Errorf("read track %d (and %d more)", got, len(reads))
	}
	// Plex Web direct play asks for it as an ASS script.
	rec = get(s, "/subtitles/:/transcode/universal/start?path=%2Flibrary%2Fmetadata%2F1", "t", "X-Plex-Product", "Plex Web", "X-Plex-Platform", "Chrome")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "From the file") {
		t.Errorf("Plex Web: %d %q", rec.Code, rec.Body.String())
	}
}

// English audio, subtitles only for other languages: the file's forced
// English track (signs, foreign lines) is still turned on, as PMS does,
// and the Android row of a Matroska stream keeps its index (#191).
func TestForcedTrackOnAndAndroidIndex(t *testing.T) {
	s := testServer()
	s.DirectPlayOnly = func() bool { return false }
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	mi := releaseInfo("eng", "eng")
	mi.Streams[3].Forced = true
	m.SetStream("http://x/a.mkv", mi)
	s.Catalog = catalog.New(m)
	s.SubtitleOn = func(context.Context, string) string { return "" }
	forced := true
	s.ForcedSubtitles = func() bool { return forced }
	if got := selectedLang(get(s, "/library/metadata/1", "t").Body.String()); got != "eng" {
		t.Fatalf("forced English not on: %q", got)
	}
	android := []string{"X-Plex-Product", "Plex for Android (TV)", "X-Plex-Platform", "Android"}
	body := get(s, "/video/:/transcode/universal/decision?path=%2Flibrary%2Fmetadata%2F1&protocol=http&directPlay=0&directStream=1&session=a", "t", android...).Body.String()
	for _, l := range streamTags(body) {
		if strings.Contains(l, `selected="1"`) && (!strings.Contains(l, `index="3"`) || !strings.Contains(l, `location="segments-av"`)) {
			t.Errorf("android row: %s", l)
		}
	}
	forced = false
	if got := selectedLang(get(s, "/library/metadata/1", "t").Body.String()); got != "" {
		t.Errorf("subtitles never: %q on", got)
	}
}

// Plex Web's Upload Subtitles and deleting a saved subtitle, answered as
// PMS does; the uploaded one is turned on.
func TestSubtitleUploadAndDelete(t *testing.T) {
	s := testServer()
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	m.SetStream("http://x/a.mkv", releaseInfo("eng"))
	s.Catalog = catalog.New(m)
	path := filepath.Join(t.TempDir(), "es.srt")
	var gotLang string
	s.UploadSubtitle = func(_ context.Context, got *catalog.Movie, code, name string, data []byte) error {
		gotLang = code
		os.WriteFile(path, data, 0o644)
		got.SetSidecars([]catalog.Sidecar{{Language: code, Code2: "spa", Name: "Spanish", Provider: "Uploaded", Path: path}})
		return nil
	}
	deleted := ""
	s.DeleteSubtitle = func(_ context.Context, got *catalog.Movie, p string) error {
		deleted = p
		got.SetSidecars(nil)
		return nil
	}
	post := func(q, body string) int {
		req := httptest.NewRequest("POST", "/library/metadata/1/subtitles?"+q, strings.NewReader(body))
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	srt := "1\n00:00:01,000 --> 00:00:02,000\nHola\n"
	for _, c := range []struct {
		q, body string
		want    int
	}{{"title=Film.es.srt&format=srt", "", 406}, {"title=Film&format=srt", srt, 500}, {"title=Film.es.idx&format=vobsub", srt, 400}} {
		if got := post(c.q, c.body); got != c.want {
			t.Errorf("%s: %d, want %d", c.q, got, c.want)
		}
	}
	if got := post("title=Film.2020.Spanish.srt&format=srt", srt); got != 200 || gotLang != "es" {
		t.Fatalf("upload: %d lang %q", got, gotLang)
	}
	if got := selectedLang(get(s, "/library/metadata/1", "t").Body.String()); got != "spa" {
		t.Errorf("uploaded subtitle not on: %q", got)
	}
	del := func(id int) int {
		req := httptest.NewRequest("DELETE", fmt.Sprintf("/library/streams/%d", id), nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	if got := del(103); got != 403 {
		t.Errorf("deleting the file's own track: %d", got)
	}
	if got := del(100 + sidecarBase); got != 200 || deleted != path {
		t.Errorf("delete: %d %q", got, deleted)
	}
	if got := selectedLang(get(s, "/library/metadata/1", "t").Body.String()); got != "" {
		t.Errorf("still on after delete: %q", got)
	}
	// Friends cannot.
	s.Account = func(context.Context, int64) Account { return Account{} }
	if got := post("title=Film.es.srt&format=srt", srt); got != 403 {
		t.Errorf("friend upload: %d", got)
	}
}

// Review fixes: a language no provider has is not asked for again on every
// request; a forced track is never replaced by a full downloaded subtitle;
// a forced picture track is not turned on for Plex for Roku.
func TestForcedAndMissedLanguages(t *testing.T) {
	s := testServer()
	s.DirectPlayOnly = func() bool { return false }
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	mi := releaseInfo("eng", "eng")
	mi.Streams[3].Forced = true
	m.SetStream("http://x/a.mkv", mi)
	s.Catalog = catalog.New(m)
	asks := 0
	s.FetchSubtitleLanguage = func(context.Context, *catalog.Movie, string) bool { asks++; return false }
	for range 3 {
		<-s.startLanguage(m, "eng")
	}
	if asks != 1 {
		t.Errorf("asked %d times for a language nobody has", asks)
	}
	path := filepath.Join(t.TempDir(), "en.srt")
	os.WriteFile(path, []byte("1\n00:00:01,000 --> 00:00:02,000\nEvery line\n"), 0o644)
	m.SetSidecars([]catalog.Sidecar{{Language: "en", Code2: "eng", Name: "English", Path: path}})
	s.ExtractSubtitle = func(context.Context, string, int) ([]byte, error) {
		return []byte("1\n00:00:05,000 --> 00:00:06,000\nSign\n"), nil
	}
	forced := s.subTracks(context.Background(), m, true)[1]
	if data, err := s.inFileSub(context.Background(), m, forced); err != nil || !strings.Contains(string(data), "Sign") {
		t.Errorf("forced track: %q %v", data, err)
	}

	pgs := &catalog.Movie{ID: 2, Title: "Remux", Year: 2020}
	pi := releaseInfo()
	pi.Streams = append(pi.Streams, catalog.Stream{Index: 2, Type: 3, Codec: "hdmv_pgs_subtitle", Language: "eng", Forced: true})
	pgs.SetStream("http://x/b.mkv", pi)
	s.Catalog = catalog.New(pgs)
	s.SubtitleOn = func(context.Context, string) string { return "" }
	s.ForcedSubtitles = func() bool { return true }
	if got := selectedLang(get(s, "/library/metadata/2", "t", rokuHeaders...).Body.String()); got != "" {
		t.Errorf("forced PGS turned on for the Roku: %q", got)
	}
	if got := selectedLang(get(s, "/library/metadata/2", "t", "X-Plex-Product", "Plex for Android (TV)", "X-Plex-Platform", "Android").Body.String()); got != "eng" {
		t.Errorf("forced PGS not on for Android: %q", got)
	}
}
