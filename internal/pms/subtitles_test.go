package pms

import (
	"context"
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
	req = httptest.NewRequest("GET", "/library/streams/181", nil)
	req.Header.Set("X-Plex-Token", "t")
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("missing sidecar: %d", rec.Code)
	}
}
