package pms

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
