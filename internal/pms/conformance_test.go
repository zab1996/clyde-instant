package pms

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// The lab PMS's test movie, as Clyde Instant would have probed it.
func testCatalog() *catalog.Catalog {
	return catalog.New(&catalog.Movie{
		ID: 1, TMDBID: 10331, Title: "Night of the Living Dead", Year: 1968,
		Summary: "A ragtag group of Pennsylvanians barricade themselves in an old farmhouse.",
		Tagline: "If it doesn't scare you, you're already dead!", ContentRating: "Not Rated",
		Studio: "Image Ten", Released: "1968-10-04", Genres: []string{"Horror", "Thriller"},
		Poster: "poster.jpg", Art: "art.jpg", File: "Night of the Living Dead (1968).mkv", AddedAt: 1793228845,
		Media: &catalog.MediaInfo{Container: "mkv", DurationMs: 120021, Size: 39932434, BitrateK: 2662,
			Streams: []catalog.Stream{
				{Index: 0, Type: 1, Codec: "h264", Profile: "high", Language: "eng", Width: 1280, Height: 720, FrameRate: 24, BitDepth: 8, Level: 31},
				{Index: 1, Type: 2, Codec: "aac", Language: "eng", Channels: 1, SampleRate: 48000, Default: true},
			}},
	})
}

func testServer() *Server {
	return &Server{MachineID: "0123456789abcdef0123456789abcdef01234567", FriendlyName: "Clyde Instant", OwnerName: "owner",
		Catalog:   testCatalog(),
		Authorize: func(context.Context, string) (bool, error) { return true, nil }}
}

type exchange struct {
	Method   string `json:"method"`
	URL      string `json:"url"`
	Status   int    `json:"status"`
	RespBody string `json:"response_body"`
}

func loadFixtures(t *testing.T) []exchange {
	t.Helper()
	var out []exchange
	for _, name := range []string{"har-firefox-play.jsonl", "scripted-baseline.jsonl", "scripted-playback.jsonl"} {
		f, err := os.Open("../../testdata/pms/sessions/" + name)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 8<<20)
		for sc.Scan() {
			var e exchange
			if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
				t.Fatal(err)
			}
			out = append(out, e)
		}
		f.Close()
	}
	return out
}

// keyPaths lists every field path in a PMS JSON body, e.g.
// MediaContainer.Metadata[].Media[].Part[].key.
func keyPaths(prefix string, v any, out map[string]bool) {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			out[p] = true
			keyPaths(p, child, out)
		}
	case []any:
		for _, child := range t {
			keyPaths(prefix+"[]", child, out)
		}
	}
}

// omitted are fields real PMS sends that Clyde Instant deliberately leaves out
// (for now). Each is a reviewed decision, not an accident.
var omitted = map[string]string{
	// Ratings, slugs and artwork variants come from Plex's own metadata agent.
	"slug": "plex metadata", "rating": "plex metadata", "audienceRating": "plex metadata",
	"ratingImage": "plex metadata", "audienceRatingImage": "plex metadata", "contentRatingAge": "plex metadata",
	"hasPremiumPrimaryExtra": "plex metadata", "UltraBlurColors": "plex metadata",
	"chromaLocation": "not probed", "chromaSubsampling": "not probed", "hasScalingMatrix": "not probed",
	"refFrames": "not probed", "languageTag": "not probed",
	"Country": "metadata in Phase 2", "Director": "metadata in Phase 2", "Writer": "metadata in Phase 2",
	"Role": "metadata in Phase 2", "Producer": "metadata in Phase 2", "Rating": "metadata in Phase 2",
	"Similar": "metadata in Phase 2", "Field": "no editable fields", "Location": "no folders",
	"Extras": "no extras", "OnDeck": "no on-deck", "Related": "no related hubs", "Chapter": "no chapters",
	"Marker": "no intro markers", "Preferences": "no item prefs", "viewOffset": "no watch state",
	"lastViewedAt": "no watch state", "viewCount": "no watch state", "Ultrablur": "plex metadata",
	"ratingCount": "plex metadata", "primaryExtraKey": "no extras", "chapterSource": "no chapters",
	"clearLogo": "plex metadata", "Bandwidths": "client bandwidth hints", "playbackState": "client bandwidth hints",
	"CommonSenseMedia": "plex metadata", "metadataAgentProviderGroupId": "plex metadata agent",
	"Action": "no Continue Watching actions yet",
}

func isOmitted(path string) bool {
	for _, seg := range strings.Split(strings.ReplaceAll(path, "[]", ""), ".") {
		if _, ok := omitted[seg]; ok {
			return true
		}
	}
	return false
}

func TestConformanceAgainstRecordedPMS(t *testing.T) {
	fixtures := loadFixtures(t)
	handler := testServer().Handler()

	// Endpoints Plex Web needs to browse and start playback.
	targets := []string{"/identity", "/library/sections", "/library/sections/1/all", "/library/metadata/1",
		"/hubs", "/media/providers", "/playQueues", "/video/:/transcode/universal/decision"}

	for _, target := range targets {
		var fx *exchange
		for i := range fixtures {
			u, _ := url.Parse(fixtures[i].URL)
			if u.Path == target && strings.HasPrefix(fixtures[i].RespBody, "{") && fixtures[i].Status == 200 {
				fx = &fixtures[i]
				break
			}
		}
		if fx == nil {
			t.Errorf("%s: no JSON fixture recorded", target)
			continue
		}
		t.Run(strings.Trim(target, "/"), func(t *testing.T) {
			req := httptest.NewRequest(fx.Method, fx.URL, nil)
			req.Header.Set("Accept", "application/json")
			req.Header.Set("X-Plex-Token", "test")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			var want, got any
			if err := json.Unmarshal([]byte(fx.RespBody), &want); err != nil {
				t.Fatalf("fixture: %v", err)
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("clyde-instant returned invalid JSON: %v", err)
			}
			wantPaths, gotPaths := map[string]bool{}, map[string]bool{}
			keyPaths("", want, wantPaths)
			keyPaths("", got, gotPaths)
			var missing []string
			for p := range wantPaths {
				if !gotPaths[p] && !isOmitted(p) {
					missing = append(missing, p)
				}
			}
			sort.Strings(missing)
			for _, p := range missing {
				t.Errorf("missing field %s", p)
			}
		})
	}
}
