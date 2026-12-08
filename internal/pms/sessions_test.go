package pms

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/markers"
)

func TestSessionsTrackDirectPlay(t *testing.T) {
	s := testServer()
	file := filepath.Join(t.TempDir(), "movie.mkv")
	if err := os.WriteFile(file, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	m := s.Catalog.Get(t.Context(), 1)
	m.File = file
	h := s.Handler()
	do := func(path string, hdr map[string]string) {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", "t")
		req.Header.Set("X-Plex-Client-Identifier", "client-1")
		req.Header.Set("X-Plex-Product", "Plex for Windows")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code >= 400 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}

	do("/video/:/transcode/universal/decision?path=/library/metadata/1&directPlay=1", nil)
	do("/library/parts/1/1793228845/file.mkv", map[string]string{"Range": "bytes=0-1023"})
	do("/:/timeline?ratingKey=1&state=playing&time=60000&duration=120021", nil)

	got := s.Sessions()
	if len(got) != 1 {
		t.Fatalf("sessions = %d, want 1", len(got))
	}
	g := got[0]
	if g.Title != "Night of the Living Dead" || g.Mode != ModeDirectPlay || g.State != "playing" ||
		g.PositionMs != 60000 || g.Bytes != 1024 || g.Product != "Plex for Windows" || g.Video != "720p H.264" {
		t.Errorf("session = %+v", g)
	}

	do("/:/timeline?ratingKey=1&state=stopped&time=61000", nil)
	if n := len(s.Sessions()); n != 0 {
		t.Errorf("after stop: %d sessions", n)
	}
}

func TestPlayQueueCarriesMarkers(t *testing.T) {
	s := testServer()
	s.Markers = func(context.Context, *catalog.Movie) []markers.Marker {
		return []markers.Marker{{Type: "intro", StartMs: 1000, EndMs: 5000},
			{Type: "credits", StartMs: 100000, EndMs: 120021, Final: true}}
	}
	req := httptest.NewRequest("POST", "/playQueues?uri=server%3A%2F%2Fx%2Fcom.plexapp.plugins.library%2Flibrary%2Fmetadata%2F1&includeMarkers=1", nil)
	req.Header.Set("X-Plex-Token", "t")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, want := range []string{`<Marker id="101" type="intro" startTimeOffset="1000" endTimeOffset="5000"`, `type="credits"`, `final="1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("play queue lacks %s:\n%s", want, body)
		}
	}
}

func TestPartFailoverToFreshLink(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "expired", http.StatusServiceUnavailable)
	}))
	defer dead.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f.mkv", time.Time{}, strings.NewReader(strings.Repeat("x", 4096)))
	}))
	defer good.Close()

	s := testServer()
	m := s.Catalog.Get(t.Context(), 1)
	m.File = "" // remote
	m.SetStream(dead.URL, m.Info())
	m.SetOrigin("Night.1968.1080p", "torbox")
	refreshed := 0
	s.Refresh = func(ctx context.Context, mv *catalog.Movie) error {
		refreshed++
		mv.SetStream(good.URL, mv.Info())
		return nil
	}
	req := httptest.NewRequest("GET", "/library/parts/1/1793228845/file.mkv", nil)
	req.Header.Set("X-Plex-Token", "t")
	req.Header.Set("Range", "bytes=0-99")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.Len() != 100 || refreshed != 1 {
		t.Errorf("status %d, %d bytes, %d refreshes", rec.Code, rec.Body.Len(), refreshed)
	}
}
