package pms

import (
	"context"
	"encoding/xml"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/stream"
)

// Plex Web reads ids as JavaScript numbers: they must be exact as float64
// and still differ between an item's streams.
func TestStreamIDsAreExactInJavaScript(t *testing.T) {
	film := &catalog.Movie{ID: 10_000_603}
	if id := childID(film, 1); id != 1_000_060_301 {
		t.Errorf("a film's stream ids changed: %d", id)
	}
	ep := &catalog.Movie{ID: catalog.EpisodeKey(1396, 5, 14)}
	seen := map[float64]bool{}
	for n := range 100 {
		id := childID(ep, n)
		if id >= 1<<53 || seen[float64(id)] {
			t.Fatalf("stream %d has id %d: too large or not unique", n, id)
		}
		seen[float64(id)] = true
	}
}

func TestStreamTitlesReadWell(t *testing.T) {
	for _, tc := range []struct {
		st   catalog.Stream
		want string
	}{
		{catalog.Stream{Type: 1, Codec: "hevc", Width: 3840, Height: 1600}, "4K (HEVC)"},
		{catalog.Stream{Type: 1, Codec: "h264", Width: 1920, Height: 800}, "1080p (H.264)"},
		{catalog.Stream{Type: 1, Codec: "mpeg4", Width: 320, Height: 240}, "SD (MPEG4)"},
		{catalog.Stream{Type: 2, Codec: "ac3", Language: "ita", Channels: 6}, "Italian (AC3 5.1)"},
		// As PMS: the format, SDH and forced; the apps decide from codec.
		{catalog.Stream{Type: 3, Codec: "subrip", Language: "por"}, "Portuguese (SRT)"},
		{catalog.Stream{Type: 3, Codec: "subrip"}, "Unknown (SRT)"},
		{catalog.Stream{Type: 3, Codec: "hdmv_pgs_subtitle", Language: "eng", Forced: true}, "English (PGS Forced)"},
		{catalog.Stream{Type: 3, Codec: "subrip", Language: "eng", Title: "English SDH"}, "English SDH (SRT)"},
	} {
		if got := attr(streamNode(1, tc.st, 0, false), "displayTitle"); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

// Changing the Versions applies to titles opened before, but not to one
// somebody is watching.
func TestOutdatedReleaseIsPickedAgain(t *testing.T) {
	s := testServer()
	cat := remoteMKV()
	s.Catalog = cat
	outdated := false
	s.Outdated = func(*catalog.Movie) bool { return outdated }
	resolves := 0
	s.Resolve = func(context.Context, *catalog.Movie) error { resolves++; return nil }
	open(s, "Plex+for+Windows", "Windows")
	if resolves != 0 {
		t.Fatal("picked again without a reason")
	}
	outdated = true
	open(s, "Plex+for+Windows", "Windows")
	if resolves != 1 {
		t.Fatalf("%d resolves after the Versions changed, want 1", resolves)
	}
	s.sessions.touch(httptest.NewRequest("GET", "/x?X-Plex-Client-Identifier=tv", nil), s.view(context.Background(), cat.Movie(1)), nil)
	open(s, "Plex+for+Windows", "Windows")
	if resolves != 1 {
		t.Error("the file changed under a viewer")
	}
}

func TestEpisodesNameTheirLibrary(t *testing.T) {
	s := testServer()
	ep := &catalog.Movie{Show: &catalog.Show{Title: "Severance"}, Season: 2, Number: 3, Title: "Who Is Alive?"}
	if got := attr(s.itemContainer(ep), "librarySectionID"); got != tvSectionID {
		t.Errorf("episode is in library %v", got)
	}
	if got := ep.DisplayTitle(); got != "Severance S02E03" {
		t.Errorf("display title %q", got)
	}
}

// The session id comes from the client and ends up in the manifest.
func TestManifestEscapesTheSession(t *testing.T) {
	s := testServer()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	var err error
	if s.Streams, err = stream.NewManager(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	s.Catalog = remoteMKV()
	s.Resolve = func(context.Context, *catalog.Movie) error { return nil }
	req := httptest.NewRequest("GET", `/video/:/transcode/universal/start.mpd?path=%2Flibrary%2Fmetadata%2F1&session=a%22%3E%3Cx%26`, nil)
	req.Header.Set("X-Plex-Token", "t")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	defer s.Streams.Close()
	var doc struct {
		XMLName xml.Name
	}
	if err := xml.Unmarshal(rec.Body.Bytes(), &doc); err != nil || strings.Contains(rec.Body.String(), "<x") {
		t.Errorf("manifest: %v\n%s", err, rec.Body)
	}
}

// Every track of the file that says its language has the languageTag PMS gives.
func TestTracksHaveALanguageTag(t *testing.T) {
	for _, typ := range []int{2, 3} {
		for code, want := range map[string]any{"eng": "en", "fra": "fr", "kan": "kn", "und": nil, "": nil} {
			if got := attr(streamNode(1, catalog.Stream{Type: typ, Codec: "x", Language: code}, 0, false), "languageTag"); got != want {
				t.Errorf("type %d %q: %v, want %v", typ, code, got, want)
			}
		}
	}
	if got := attr(streamNode(1, catalog.Stream{Type: 3, Codec: "subrip", Language: "kan"}, 0, false), "displayTitle"); got != "Kannada (SRT)" {
		t.Errorf("a less common language: %v", got)
	}
}
