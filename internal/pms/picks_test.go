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

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
)

// releaseA and releaseB are two releases of one film with the same tracks
// in another order: the fourth stream is English in one, Arabic in the other.
func releaseInfo(subs ...string) *catalog.MediaInfo {
	mi := &catalog.MediaInfo{Container: "mkv", DurationMs: 1000, BitrateK: 8000, Streams: []catalog.Stream{
		{Index: 0, Type: 1, Codec: "h264", Width: 1920, Height: 1080, BitDepth: 8},
		{Index: 1, Type: 2, Codec: "aac", Language: "eng", Channels: 2},
	}}
	for i, l := range subs {
		mi.Streams = append(mi.Streams, catalog.Stream{Index: 2 + i, Type: 3, Codec: "subrip", Language: l})
	}
	return mi
}

func streamTags(body string) []string {
	return regexp.MustCompile(`<Stream [^>]*streamType="3"[^>]*>`).FindAllString(body, -1)
}

func selectedLang(body string) string {
	for _, l := range streamTags(body) {
		if strings.Contains(l, `selected="1"`) {
			if m := regexp.MustCompile(`languageCode="(\w+)"`).FindStringSubmatch(l); m != nil {
				return m[1]
			}
			return "?"
		}
	}
	return ""
}

func get(s *Server, path, token string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("X-Plex-Token", token)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// Stormy: English picked on the Roku, Arabic on the Mac. The pick was the
// track's number, and the Mac played another release, where that number
// was Arabic. It is now the track's language.
func TestSubtitlePickFollowsTheLanguage(t *testing.T) {
	s := testServer()
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	m.SetStream("http://x/a.mkv", releaseInfo("ara", "eng"))
	s.Catalog = catalog.New(m)
	english := childID(m, 4) // the fourth stream: English in release A
	req := httptest.NewRequest("PUT", fmt.Sprintf("/library/parts/1?subtitleStreamID=%d", english), nil)
	req.Header.Set("X-Plex-Token", "t")
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	if got := selectedLang(get(s, "/library/metadata/1", "t").Body.String()); got != "eng" {
		t.Fatalf("release A: %q selected", got)
	}
	m.SetStream("http://x/b.mkv", releaseInfo("eng", "ara"))
	body := get(s, "/library/metadata/1", "t").Body.String()
	if got := selectedLang(body); got != "eng" {
		t.Errorf("release B: %q selected, want eng\n%s", got, strings.Join(streamTags(body), "\n"))
	}
	// Off stays off on any release.
	req = httptest.NewRequest("PUT", "/library/parts/1?subtitleStreamID=0", nil)
	req.Header.Set("X-Plex-Token", "t")
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	m.SetStream("http://x/a.mkv", releaseInfo("ara", "eng"))
	if got := selectedLang(get(s, "/library/metadata/1", "t").Body.String()); got != "" {
		t.Errorf("off: %q selected", got)
	}
}

// The sound track picked follows its language the same way.
func TestAudioPickFollowsTheLanguage(t *testing.T) {
	s := testServer()
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	info := func(langs ...string) *catalog.MediaInfo {
		mi := &catalog.MediaInfo{Container: "mkv", DurationMs: 1000, Streams: []catalog.Stream{{Index: 0, Type: 1, Codec: "h264", Height: 1080}}}
		for i, l := range langs {
			mi.Streams = append(mi.Streams, catalog.Stream{Index: 1 + i, Type: 2, Codec: "ac3", Language: l, Channels: 6})
		}
		return mi
	}
	m.SetStream("http://x/a.mkv", info("fre", "eng"))
	s.Catalog = catalog.New(m)
	req := httptest.NewRequest("PUT", fmt.Sprintf("/library/parts/1?audioStreamID=%d", childID(m, 3)), nil)
	req.Header.Set("X-Plex-Token", "t")
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	m.SetStream("http://x/b.mkv", info("eng", "fre"))
	if as := s.audioTrack(context.Background(), m); as == nil || as.Language != "eng" {
		t.Errorf("release B plays %+v, want English", as)
	}
}

// Stormy: only English wanted, yet the list had every language a MULTi
// release carries. The file's tracks in other languages are left out;
// tracks that do not say their language stay.
func TestOnlyWantedSubtitleLanguagesListed(t *testing.T) {
	s := testServer()
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	m.SetStream("http://x/a.mkv", releaseInfo("ara", "eng", "fre", "und", "chi"))
	s.Catalog = catalog.New(m)
	s.SubtitleLanguages = func() []string { return []string{"en"} }
	tags := streamTags(get(s, "/library/metadata/1", "t").Body.String())
	if len(tags) != 2 || !strings.Contains(tags[0], `languageCode="eng"`) || strings.Contains(tags[1], "languageCode") {
		t.Errorf("listed:\n%s", strings.Join(tags, "\n"))
	}
	s.SubtitleLanguages = func() []string { return nil }
	if tags := streamTags(get(s, "/library/metadata/1", "t").Body.String()); len(tags) != 5 {
		t.Errorf("no languages set: %d listed, want all 5", len(tags))
	}
}

// Plex for Roku asks for subtitles as WebVTT; it was given SRT and showed
// nothing. Its probes of subtitles not downloaded yet get no content at once.
func TestRokuGetsWebVTT(t *testing.T) {
	s := testServer()
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	m.SetStream("http://x/a.mkv", releaseInfo())
	s.Catalog = catalog.New(m)
	path := filepath.Join(t.TempDir(), "en.srt")
	os.WriteFile(path, []byte("1\n00:00:01,000 --> 00:00:02,500\nHello\n"), 0o644)
	fetched := 0
	s.FetchSubtitles = func(context.Context, *catalog.Movie) { fetched++ }
	m.SetSidecars([]catalog.Sidecar{
		{Language: "en", Code2: "eng", Name: "English", Path: path, Selected: true},
		{Language: "fr", Code2: "fre", Name: "French", Pending: true},
	})
	roku := []string{"X-Plex-Product", "Plex for Roku", "X-Plex-Platform", "Roku"}
	key := sidecarKey(m, 0)
	for _, p := range []string{key + "?format=webvtt", key + ".vtt"} {
		rec := get(s, p, "t", roku...)
		if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/vtt") ||
			rec.Body.String() != "WEBVTT\n\n00:00:01.000 --> 00:00:02.500\nHello\n\n" {
			t.Errorf("%s: %d %s %q", p, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
		}
	}
	if rec := get(s, key+"?encoding=utf-8&format=srt", "t", roku...); rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "1\n") {
		t.Errorf("srt: %d %q", rec.Code, rec.Body.String())
	}
	if rec := get(s, sidecarKey(m, 1), "t", roku...); rec.Code != 204 || fetched != 0 {
		t.Errorf("Roku probe of a pending subtitle: %d, fetched %d", rec.Code, fetched)
	}
}

// Conversions on: subtitles=burn draws the picked subtitle in; Plex for Roku
// left to decide gets picture subtitles drawn in, text ones it shows itself.
// A 4K file looks for a 1080p release to convert instead.
func TestBurnPlan(t *testing.T) {
	s := testServer()
	s.DirectPlayOnly = func() bool { return false }
	s.VideoEncoder = func() string { return "cpu" }
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	mi := releaseInfo("eng")
	mi.Streams[0].Width, mi.Streams[0].Height = 3840, 2160
	mi.Streams = append(mi.Streams, catalog.Stream{Index: 3, Type: 3, Codec: "hdmv_pgs_subtitle", Language: "fre"})
	m.SetStream("http://x/a.mkv", mi)
	s.Catalog = catalog.New(m)
	path := filepath.Join(t.TempDir(), "en.srt")
	os.WriteFile(path, []byte("1\n00:00:01,000 --> 00:00:02,500\nHello\n"), 0o644)
	m.SetSidecars([]catalog.Sidecar{{Language: "en", Code2: "eng", Name: "English", Path: path, Selected: true}})

	plan := func(query string, roku bool) playPlan {
		r := httptest.NewRequest("GET", "/video/:/transcode/universal/decision?"+query, nil)
		if roku {
			r.Header.Set("X-Plex-Product", "Plex for Roku")
		}
		r = r.WithContext(context.WithValue(r.Context(), classKey{}, compat.Native))
		return s.plan(r, m)
	}
	p := plan("protocol=hls&directPlay=0&directStream=1&subtitles=burn", false)
	if b := p.out.Video.Burn; b == nil || b.File == "" || !p.burnOnly || !p.swap || p.fit.MaxHeight != 1080 || p.video.Height != 1080 {
		t.Fatalf("burn: %+v burn=%+v", p, b)
	}
	if b, _ := os.ReadFile(p.out.Video.Burn.File); !strings.Contains(string(b), "Hello") {
		t.Errorf("burn file: %q", b)
	}
	if p := plan("protocol=hls&directPlay=1&directStream=1&subtitles=auto", true); p.why != "" {
		t.Errorf("Roku auto with a text subtitle converted: %q", p.why)
	}
	if p := plan("protocol=hls&directPlay=1&directStream=1&subtitles=none", false); p.why != "" {
		t.Errorf("no subtitles converted: %q", p.why)
	}
	// French picture subtitle picked on the Roku.
	req := httptest.NewRequest("PUT", fmt.Sprintf("/library/parts/1?subtitleStreamID=%d", childID(m, 4)), nil)
	req.Header.Set("X-Plex-Token", "t")
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	p = plan("protocol=hls&directPlay=1&directStream=1&subtitles=auto", true)
	if b := p.out.Video.Burn; b == nil || b.File != "" || b.Stream != 3 {
		t.Errorf("Roku PGS: why=%q burn=%+v", p.why, b)
	}
	// Direct play only: never converted (the plan is refused).
	s.DirectPlayOnly = func() bool { return true }
	if p := plan("protocol=hls&directPlay=0&directStream=1&subtitles=burn", false); p.why != "" && !s.planRefused(httptest.NewRequest("GET", "/", nil), p) {
		t.Errorf("direct play only converted: %q", p.why)
	}
}

// The decision says the picked subtitle is drawn in.
func TestBurnDecision(t *testing.T) {
	s := testServer()
	s.DirectPlayOnly = func() bool { return false }
	s.VideoEncoder = func() string { return "cpu" }
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	m.SetStream("http://x/a.mkv", releaseInfo("eng"))
	s.Catalog = catalog.New(m)
	path := filepath.Join(t.TempDir(), "en.srt")
	os.WriteFile(path, []byte("1\n00:00:01,000 --> 00:00:02,500\nHello\n"), 0o644)
	m.SetSidecars([]catalog.Sidecar{{Language: "en", Code2: "eng", Name: "English", Path: path, Selected: true}})
	body := get(s, "/video/:/transcode/universal/decision?path=%2Flibrary%2Fmetadata%2F1&protocol=hls&directPlay=1&directStream=1&subtitles=burn&session=x", "t").Body.String()
	var burned string
	for _, l := range streamTags(body) {
		if strings.Contains(l, `selected="1"`) {
			burned = l
		}
	}
	if !strings.Contains(body, `generalDecisionCode="1001"`) || !strings.Contains(burned, `decision="burn"`) {
		t.Errorf("decision:\n%s", body)
	}
}
