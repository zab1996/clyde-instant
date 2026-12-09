package pms

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// Play fetches subtitles before the play queue answers: the answer lists
// the sidecar selected, with a key the app downloads it from.
func TestPlayQueueOffersDownloadedSubtitle(t *testing.T) {
	s := testServer()
	path := filepath.Join(t.TempDir(), "fr.srt")
	os.WriteFile(path, []byte("1\n00:00:01,000 --> 00:00:02,000\nBonjour\n"), 0o644)
	called := 0
	s.PlayStarting = func(_ context.Context, m *catalog.Movie) {
		called++
		m.SetSidecars([]catalog.Sidecar{{Language: "fr", Code2: "fre", Name: "French", Provider: "SubDL", Path: path, Selected: true}})
	}
	req := httptest.NewRequest("POST", "/playQueues?uri=server%3A%2F%2Fx%2Fcom.plexapp.plugins.library%2Flibrary%2Fmetadata%2F1", nil)
	req.Header.Set("X-Plex-Token", "t")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	body := rec.Body.String()
	if called != 1 {
		t.Fatalf("PlayStarting called %d times", called)
	}
	for _, want := range []string{`streamType="3"`, `codec="srt"`, `key="/library/streams/180"`, `languageCode="fre"`, `selected="1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("play queue lacks %s:\n%s", want, body)
		}
	}
	req = httptest.NewRequest("GET", "/library/streams/180", nil)
	req.Header.Set("X-Plex-Token", "t")
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Bonjour") {
		t.Fatalf("sidecar: %d %q", rec.Code, rec.Body.String())
	}
	// Plezy names the format: /library/streams/180.srt
	req = httptest.NewRequest("GET", "/library/streams/180.srt?encoding=utf-8", nil)
	req.Header.Set("X-Plex-Token", "t")
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Bonjour") {
		t.Fatalf("sidecar with extension: %d %q", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest("GET", "/library/streams/181", nil)
	req.Header.Set("X-Plex-Token", "t")
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("missing sidecar: %d", rec.Code)
	}
}

// Plex Web reads the chosen subtitle as an ASS script from an address that
// does not name it.
func TestPlexWebGetsTheChosenSubtitle(t *testing.T) {
	s := testServer()
	s.Viewer = func(_ context.Context, token string) int64 { return map[string]int64{"a": 1, "b": 2}[token] }
	dir := t.TempDir()
	var scs []catalog.Sidecar
	for _, l := range []string{"en", "fr"} {
		p := filepath.Join(dir, l+".srt")
		if err := os.WriteFile(p, []byte("1\n00:00:01,000 --> 00:00:02,000\nline "+l+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		scs = append(scs, catalog.Sidecar{Language: l, Name: l, Path: p, Selected: l == "en"})
	}
	m := s.Catalog.Get(context.Background(), 1)
	m.SetSidecars(scs)
	ask := func(method, path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("X-Plex-Token", token)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	const script = "/subtitles/:/transcode/universal/start?path=%2Flibrary%2Fmetadata%2F1&subtitles=sidecar"
	rec := ask("GET", script, "a")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/x-ssa") || !strings.Contains(rec.Body.String(), "line en") {
		t.Fatalf("script: %d %s\n%s", rec.Code, rec.Header(), rec.Body)
	}
	french := childID(m, sidecarBase+1)
	if rec := ask("PUT", fmt.Sprintf("/library/parts/1?subtitleStreamID=%d&allParts=1", french), "a"); rec.Code != 200 {
		t.Fatalf("choosing: %d", rec.Code)
	}
	if body := ask("GET", script, "a").Body.String(); !strings.Contains(body, "line fr") {
		t.Errorf("after choosing French:\n%s", body)
	}
	if body := ask("GET", script, "b").Body.String(); !strings.Contains(body, "line en") {
		t.Error("one viewer's choice changed another's")
	}
	selected := func(token string) string {
		for _, l := range strings.Split(ask("GET", "/library/metadata/1", token).Body.String(), "\n") {
			if strings.Contains(l, `streamType="3"`) && strings.Contains(l, `selected="1"`) {
				return l
			}
		}
		return ""
	}
	if l := selected("a"); !strings.Contains(l, fmt.Sprintf(`id="%d"`, french)) {
		t.Errorf("selected for a: %s", l)
	}
	ask("PUT", "/library/parts/1?subtitleStreamID=0", "a")
	if l := selected("a"); l != "" {
		t.Errorf("still selected after None: %s", l)
	}
}

// The Odyssey on Plezy: English subtitles of its own (PGS), nothing downloaded,
// subtitles set to always. The file's English track is turned on, not its
// "forced" one; a downloaded subtitle that is on wins; "never" leaves all off.
func TestEmbeddedSubtitleTurnedOn(t *testing.T) {
	odyssey := func() *catalog.Movie {
		m := &catalog.Movie{ID: 1, Title: "The Odyssey", Year: 2026, OriginalLanguage: "en"}
		m.SetStream("http://x/y", &catalog.MediaInfo{Container: "mkv", DurationMs: 1000, Streams: []catalog.Stream{
			{Index: 0, Type: 1, Codec: "h264"},
			{Index: 1, Type: 2, Codec: "dts", Language: "eng"},
			{Index: 2, Type: 3, Codec: "hdmv_pgs_subtitle", Language: "eng", Title: "Forced"},
			{Index: 3, Type: 3, Codec: "hdmv_pgs_subtitle", Language: "eng"},
			{Index: 4, Type: 3, Codec: "hdmv_pgs_subtitle", Language: "tur"},
		}})
		return m
	}
	selectedSub := func(s *Server) string {
		req := httptest.NewRequest("GET", "/library/metadata/1?X-Plex-Product=Plezy", nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		for _, l := range regexp.MustCompile(`<Stream [^>]*streamType="3"[^>]*>`).FindAllString(rec.Body.String(), -1) {
			if strings.Contains(l, `selected="1"`) {
				if m := regexp.MustCompile(`index="(\d+)"`).FindStringSubmatch(l); m != nil {
					return m[1]
				}
				return "downloaded"
			}
		}
		return ""
	}
	setup := func(on string) (*Server, *catalog.Movie) {
		s := testServer()
		m := odyssey()
		s.Catalog = catalog.New(m)
		s.SubtitleOn = func(context.Context, string) string { return on }
		return s, m
	}
	s, _ := setup("en")
	if got := selectedSub(s); got != "3" {
		t.Errorf("always + English: subtitle %q on, want the full English track (3)", got)
	}
	s, _ = setup("")
	if got := selectedSub(s); got != "" {
		t.Errorf("never: subtitle %q on", got)
	}
	s, m := setup("en")
	m.SetSidecars([]catalog.Sidecar{{Language: "en", Code2: "eng", Name: "English", Provider: "OpenSubtitles", Selected: true}})
	if got := selectedSub(s); got != "downloaded" {
		t.Errorf("with a downloaded subtitle on: %q on, want the downloaded one", got)
	}
}

// Apps that read the file straight away (Plezy) start Play there: subtitles
// are fetched then, once.
func TestReadingTheFileStartsPlay(t *testing.T) {
	s := testServer()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("data")) }))
	defer srv.Close()
	m := &catalog.Movie{ID: 1, Title: "The Odyssey", Year: 2026}
	m.SetStream(srv.URL, &catalog.MediaInfo{Container: "mkv", DurationMs: 1000, Size: 4})
	s.Catalog = catalog.New(m)
	started := make(chan struct{}, 4)
	s.PlayStarting = func(context.Context, *catalog.Movie) { started <- struct{}{} }
	for range 2 {
		req := httptest.NewRequest("GET", fmt.Sprintf("/library/parts/1/%s/file.mkv", s.tagOf(context.Background(), m)), nil)
		req.Header.Set("X-Plex-Token", "t")
		s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("reading the file did not start Play")
	}
	select {
	case <-started:
		t.Error("Play started twice for one play")
	case <-time.After(200 * time.Millisecond):
	}
}

// Plezy plays from the details answer and loads every listed subtitle as
// playback starts; it never asks for the list again. A subtitle found but not
// downloaded is listed, and asking for its file downloads it (that is Play).
func TestPendingSubtitleDownloadsWhenThePlayerAsks(t *testing.T) {
	s := testServer()
	m := s.Catalog.Get(context.Background(), 1)
	path := filepath.Join(t.TempDir(), "en.srt")
	m.SetSidecars([]catalog.Sidecar{{Language: "en", Code2: "eng", Name: "English", Pending: true}})
	fetched := 0
	s.FetchSubtitles = func(_ context.Context, got *catalog.Movie) {
		fetched++
		os.WriteFile(path, []byte("1\n00:00:01,000 --> 00:00:02,000\nHasta la vista\n"), 0o644)
		got.SetSidecars([]catalog.Sidecar{{Language: "en", Code2: "eng", Name: "English", Provider: "OpenSubtitles", Path: path}})
	}
	req := httptest.NewRequest("GET", "/library/metadata/1", nil)
	req.Header.Set("X-Plex-Token", "t")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `key="/library/streams/180"`) || fetched != 0 {
		t.Fatalf("details should list the pending subtitle without downloading (%d):\n%s", fetched, rec.Body.String())
	}
	req = httptest.NewRequest("GET", "/library/streams/180.srt", nil)
	req.Header.Set("X-Plex-Token", "t")
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Hasta la vista") || fetched != 1 {
		t.Fatalf("pending subtitle: %d %q (downloads %d)", rec.Code, rec.Body.String(), fetched)
	}
	// Nothing could be downloaded: not found, not an empty file.
	m.SetSidecars([]catalog.Sidecar{{Language: "fr", Code2: "fre", Name: "French", Pending: true}})
	s.FetchSubtitles = func(context.Context, *catalog.Movie) {}
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/library/streams/180.srt?X-Plex-Token=t", nil))
	if rec.Code != 404 {
		t.Fatalf("failed pending download: %d", rec.Code)
	}
}
