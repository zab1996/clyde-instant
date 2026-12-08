package pms

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
)

func remoteMKV() *catalog.Catalog {
	m := &catalog.Movie{ID: 1, TMDBID: 603, Title: "The Matrix", Year: 1999}
	m.SetStream("http://debrid/x.mkv", &catalog.MediaInfo{Container: "mkv", DurationMs: 1000, Streams: []catalog.Stream{
		{Index: 0, Type: 1, Codec: "h264", BitDepth: 8, Width: 1920, Height: 1080},
		{Index: 1, Type: 2, Codec: "eac3", Language: "eng", Channels: 6},
		{Index: 2, Type: 3, Codec: "hdmv_pgs_subtitle", Language: "eng"},
		{Index: 3, Type: 3, Codec: "subrip", Language: "fre"},
	}})
	return catalog.New(m)
}

func open(s *Server, product, platform string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/library/metadata/1?X-Plex-Product="+product+"&X-Plex-Platform="+platform, nil)
	req.Header.Set("X-Plex-Token", "t")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestBrowserGetsItsOwnReleaseWithDirectPlayOnly(t *testing.T) {
	s := testServer()
	cat := remoteMKV()
	s.Catalog = cat
	s.DirectPlayOnly = func() bool { return true }
	var classes []compat.Class
	s.Resolve = func(ctx context.Context, m *catalog.Movie) error {
		classes = append(classes, ClientClass(ctx))
		m.SetPickedFor(string(ClientClass(ctx)))
		return nil
	}
	open(s, "Plex+for+Windows", "Windows")
	if len(classes) != 0 {
		t.Fatalf("an app re-resolved a playable title: %v", classes)
	}
	open(s, "Plex+Web", "Firefox")
	if len(classes) != 1 || classes[0] != compat.Browser {
		t.Fatalf("browser opening an mkv: resolves %v, want one for the browser", classes)
	}
	open(s, "Plex+for+Windows", "Windows")
	if len(classes) != 2 || classes[1] != compat.Native {
		t.Fatalf("app after a browser pick: resolves %v, want the app's own pick back", classes)
	}

	// Nobody's file changes while it streams.
	m := cat.Movie(1)
	m.SetPickedFor("")
	s.sessions.touch(httptest.NewRequest("GET", "/x?X-Plex-Client-Identifier=tv", nil), m, func(*Session) {})
	open(s, "Plex+Web", "Firefox")
	if len(classes) != 2 {
		t.Fatalf("re-resolved while the title is being watched: %v", classes)
	}
}

func TestImageSubtitlesHiddenWithDirectPlayOnly(t *testing.T) {
	s := testServer()
	s.Catalog = remoteMKV()
	s.Resolve = func(context.Context, *catalog.Movie) error { return nil }
	body := open(s, "Plex+for+Windows", "Windows").Body.String()
	if !strings.Contains(body, "hdmv_pgs_subtitle") {
		t.Fatal("PGS should be listed when conversion is allowed")
	}
	s.DirectPlayOnly = func() bool { return true }
	body = open(s, "Plex+for+Windows", "Windows").Body.String()
	if strings.Contains(body, "hdmv_pgs_subtitle") || !strings.Contains(body, `codec="subrip"`) {
		t.Fatalf("direct play only: PGS must be hidden, SRT kept:\n%s", body)
	}
}
