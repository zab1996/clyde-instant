package pms

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	s.prepWG.Wait() // the release is got ready after the details are answered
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
		m.SetPick(catalog.Pick{Client: string(ClientClass(ctx))})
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
	if len(classes) != 1 {
		t.Fatalf("the app lost its own pick to the browser's: %v", classes)
	}
}

// Two people with different Versions watch one title at the same time, each
// their own file, also when the player does not say who it is.
func TestViewersWithOtherVersionsGetTheirOwnFile(t *testing.T) {
	s := testServer()
	base := &catalog.Movie{ID: 10_000_001, Title: "Dune", Year: 2021}
	base.SetStream("", catalog.Placeholder(100))
	s.Catalog = catalog.New(base)
	s.Viewer = func(_ context.Context, token string) int64 { return map[string]int64{"a": 1, "b": 2}[token] }
	s.VersionFor = func(ctx context.Context) string { return map[int64]string{1: "1080p", 2: "4k"}[ViewerID(ctx)] }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(r.URL.Path)) }))
	defer srv.Close()
	resolves := 0
	s.Resolve = func(ctx context.Context, m *catalog.Movie) error {
		resolves++
		v := s.VersionFor(ctx)
		m.SetStream(srv.URL+"/"+v, &catalog.MediaInfo{Container: "mkv", DurationMs: 1000})
		m.SetPick(catalog.Pick{Asked: v})
		return nil
	}
	get := func(path, token string) string {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", token)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Body.String()
	}
	part := regexp.MustCompile(`/library/parts/[^"]+`)
	// Opening the details gets each viewer's release ready; once it is, each
	// is given their own file.
	get("/library/metadata/10000001", "a")
	get("/library/metadata/10000001", "b")
	s.prepWG.Wait()
	a := part.FindString(get("/library/metadata/10000001", "a"))
	b := part.FindString(get("/library/metadata/10000001", "b"))
	if a == b || a == "" || resolves != 2 {
		t.Fatalf("files %q and %q after %d resolves", a, b, resolves)
	}
	for range 2 {
		if got := get(a, "a"); got != "/1080p" {
			t.Errorf("the first viewer reads %s", got)
		}
		if got := get(b, "b"); got != "/4k" {
			t.Errorf("the second viewer reads %s", got)
		}
	}
	// Changing someone's Version while they watch leaves their file alone.
	s.VersionFor = func(context.Context) string { return "4k" }
	if got := get(a, "a"); got != "/1080p" {
		t.Errorf("the file changed under a viewer: %s", got)
	}
	if resolves != 2 || base.StreamURL() != "" {
		t.Errorf("%d resolves; the library's item has %q", resolves, base.StreamURL())
	}
}

func TestImageSubtitlesHiddenWithDirectPlayOnly(t *testing.T) {
	s := testServer()
	s.Catalog = remoteMKV()
	s.Resolve = func(context.Context, *catalog.Movie) error { return nil }
	body := open(s, "Plex+for+Windows", "Windows").Body.String()
	if !strings.Contains(body, `codec="pgs"`) {
		t.Fatal("PGS should be listed when conversion is allowed")
	}
	s.DirectPlayOnly = func() bool { return true }
	// Apps that direct play draw PGS themselves; Plex for Roku and
	// browsers cannot, and nothing could draw them in.
	body = open(s, "Plex+for+Windows", "Windows").Body.String()
	if !strings.Contains(body, `codec="pgs"`) {
		t.Fatalf("direct play only: an app should still see PGS:\n%s", body)
	}
	for _, c := range [][2]string{{"Plex+for+Roku", "Roku"}, {"Plex+Web", "Chrome"}} {
		body = open(s, c[0], c[1]).Body.String()
		if strings.Contains(body, `codec="pgs"`) || !strings.Contains(body, `codec="srt"`) {
			t.Fatalf("direct play only, %s: PGS must be hidden, SRT kept:\n%s", c[0], body)
		}
	}
}

func decide(s *Server, product, platform string) string {
	req := httptest.NewRequest("GET", "/video/:/transcode/universal/decision?path=%2Flibrary%2Fmetadata%2F1&directPlay=0&directStream=1&protocol=dash&X-Plex-Product="+product+"&X-Plex-Platform="+platform, nil)
	req.Header.Set("X-Plex-Token", "t")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec.Body.String()
}

func TestBrowsersMayBeRepackagedOnly(t *testing.T) {
	cat := remoteMKV()
	m := cat.Movie(1)
	info := *m.Info()
	info.Streams = append([]catalog.Stream(nil), info.Streams...)
	info.Streams[1].Codec = "aac" // H.264 + AAC in MKV: a container change is enough
	m.SetStream(m.StreamURL(), &info)
	s := testServer()
	s.Catalog = cat
	s.DirectPlayOnly = func() bool { return true }
	s.Resolve = func(context.Context, *catalog.Movie) error { return nil }

	if body := decide(s, "Plex+Web", "Firefox"); !strings.Contains(body, `generalDecisionCode="1001"`) || strings.Contains(body, `decision="transcode"`) && !strings.Contains(body, `decision="copy"`) {
		t.Fatalf("browser, h264/aac mkv: want a copy-only conversion:\n%s", body)
	}
	// scumball: a server that cannot convert, the phone app plays only a
	// direct stream. Repackaged, nothing re-encoded.
	if body := decide(s, "Plex+for+Windows", "Windows"); !strings.Contains(body, `generalDecisionCode="1001"`) || strings.Contains(body, `decision="transcode" codec`) {
		t.Fatalf("app: direct play only should allow a direct stream:\n%s", body)
	}
	// An app that cannot play the video is refused, not converted.
	req := httptest.NewRequest("GET", "/video/:/transcode/universal/decision?path=%2Flibrary%2Fmetadata%2F1&directPlay=0&directStream=1&protocol=hls"+
		"&X-Plex-Product=Plex+for+Windows&X-Plex-Platform=Windows&X-Plex-Client-Profile-Extra="+
		url.QueryEscape("add-limitation(scope=videoCodec&scopeName=h264&type=upperBound&name=video.height&value=720)"), nil)
	req.Header.Set("X-Plex-Token", "t")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if body := rec.Body.String(); !strings.Contains(body, `transcodeDecisionCode="4005"`) {
		t.Fatalf("app over its limit: direct play only must refuse:\n%s", body)
	}
	info.Streams[1].Codec = "eac3"
	m.SetStream(m.StreamURL(), &info)
	if body := decide(s, "Plex+Web", "Firefox"); !strings.Contains(body, `transcodeDecisionCode="4005"`) {
		t.Fatalf("browser, eac3: would need a real transcode, must refuse:\n%s", body)
	}

	root := func(product, platform string) string {
		req := httptest.NewRequest("GET", "/?X-Plex-Product="+product+"&X-Plex-Platform="+platform, nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Body.String()
	}
	if b := root("Plex+Web", "Chrome"); !strings.Contains(b, `transcoderVideo="1"`) || !strings.Contains(b, `transcoderVideoRemuxOnly="1"`) {
		t.Errorf("browsers should see a remux-only transcoder:\n%s", b)
	}
	if b := root("Plex+for+Windows", "Windows"); strings.Contains(b, `transcoderVideo="1"`) {
		t.Errorf("apps should see no transcoder")
	}
}

func TestSoundIsConvertedForBrowsersOnly(t *testing.T) {
	s := testServer()
	s.Catalog = remoteMKV() // H.264 with Dolby sound
	s.DirectPlayOnly = func() bool { return true }
	s.ConvertBrowserAudio = func() bool { return true }
	resolves := 0
	s.Resolve = func(context.Context, *catalog.Movie) error { resolves++; return nil }
	body := decide(s, "Plex+Web", "Firefox")
	if resolves != 0 {
		t.Error("the Version's own release should do for a browser")
	}
	for _, want := range []string{`generalDecisionCode="1001"`, `audioCodec="aac"`, `decision="transcode" `, `codec="h264"`} {
		if !strings.Contains(body, want) {
			t.Errorf("browser: decision lacks %s:\n%s", want, body)
		}
	}
	for _, l := range strings.Split(body, "\n") {
		if strings.Contains(l, `streamType="1"`) && !strings.Contains(l, `decision="copy"`) {
			t.Errorf("the video must be copied: %s", l)
		}
		if strings.Contains(l, `streamType="2"`) && !strings.Contains(l, `codec="aac"`) {
			t.Errorf("the sound must become AAC: %s", l)
		}
	}
	body = decide(s, "Plex+for+Windows", "Windows")
	if strings.Contains(body, `audioCodec="aac"`) || !strings.Contains(body, `generalDecisionCode="1001"`) {
		t.Errorf("an app gets a direct stream with its sound as it is:\n%s", body)
	}
}

// Opening a title's details answers at once (summary, cast), without made-up
// track details; its release is got ready meanwhile. A second request while
// that runs (Plezy asking again at Play) waits for it and gets the real tracks.
func TestDetailsDoNotWaitLongForTheRelease(t *testing.T) {
	s := testServer()
	cat := remoteMKV()
	cat.Movie(1).SetStream("", catalog.Placeholder(100))
	s.Catalog = cat
	release := make(chan struct{})
	var mu sync.Mutex
	resolves := 0
	s.Resolve = func(_ context.Context, m *catalog.Movie) error {
		mu.Lock()
		resolves++
		mu.Unlock()
		<-release
		m.SetStream("http://x/y", &catalog.MediaInfo{Container: "mkv", DurationMs: 1000, Streams: []catalog.Stream{
			{Index: 0, Type: 1, Codec: "h264"}, {Index: 1, Type: 2, Codec: "eac3", Language: "eng"}}})
		return nil
	}
	open := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/library/metadata/1", nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- open() }()
	select {
	case rec := <-first:
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `title="`) {
			t.Fatalf("details: %d", rec.Code)
		}
		if b := rec.Body.String(); strings.Contains(b, "<Stream") || strings.Contains(b, `exists="1"`) ||
			strings.Contains(b, "videoCodec=") || strings.Contains(b, "audioCodec=") || strings.Contains(b, "videoResolution=") {
			t.Errorf("the first answer carries made-up file details:\n%s", b)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the first details answer waited for the release")
	}
	second := make(chan *httptest.ResponseRecorder, 1)
	go func() { second <- open() }()
	select {
	case <-second:
		t.Fatal("the second request did not wait for the release being got ready")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	select {
	case rec := <-second:
		if !strings.Contains(rec.Body.String(), `codec="eac3"`) {
			t.Errorf("the second answer lacks the real tracks:\n%s", rec.Body.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the second request never answered")
	}
	s.prepWG.Wait()
	if resolves != 1 {
		t.Errorf("%d releases got ready for two opens, want 1", resolves)
	}
}

// An app's first details answer says nothing of the file; once the release is
// ready its viewer (and nobody else but the owner) is told the title changed,
// and the answer it then gets has the real file. The same when an earlier
// release is known but another is being picked.
func TestAppIsToldWhenTheRealFileIsKnown(t *testing.T) {
	defer func(d time.Duration) { readyNoticeAfter = d }(readyNoticeAfter)
	readyNoticeAfter = 20 * time.Millisecond
	for _, stale := range []bool{false, true} {
		s := statusServer()
		cat := remoteMKV() // a known H.264 release
		if !stale {
			cat.Movie(1).SetStream("", catalog.Placeholder(100))
		}
		s.Catalog = cat
		var picked atomic.Bool
		s.Outdated = func(*catalog.Movie) bool { return !picked.Load() }
		release := make(chan struct{})
		s.Resolve = func(_ context.Context, m *catalog.Movie) error {
			<-release
			m.SetStream("http://x/y", &catalog.MediaInfo{Container: "mkv", DurationMs: 1000, Streams: []catalog.Stream{
				{Index: 0, Type: 1, Codec: "hevc", Profile: "main 10", Width: 3840, Height: 2160, BitDepth: 10, ColorTrc: "smpte2084",
					ColorPrimaries: "bt2020", ColorSpace: "bt2020nc", Chroma: "4:2:0",
					DOVI: &catalog.DOVI{Version: "1.0", Profile: 8, Level: 6, BLCompatID: 1, RPUPresent: true, BLPresent: true}},
				{Index: 1, Type: 2, Codec: "eac3", Language: "eng", Channels: 6, ChannelLayout: "5.1(side)"}}})
			picked.Store(true)
			return nil
		}
		open := func() string {
			req := httptest.NewRequest("GET", "/library/metadata/1", nil)
			req.Header.Set("X-Plex-Token", "friend")
			req.Header.Set("X-Plex-Product", "Plex for Mac")
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
			return rec.Body.String()
		}
		listen := func(user int64) *listener {
			l := &listener{userID: user, owner: user == 1, ch: make(chan notice, 4)}
			s.notifier.add(l)
			return l
		}
		friend, other := listen(2), listen(3)

		if b := open(); !strings.Contains(b, "<Part") || strings.Contains(b, "<Stream") || strings.Contains(b, "videoCodec=") {
			t.Errorf("stale %v: the first answer should have a part and no file details:\n%s", stale, b)
		}
		close(release)
		select {
		case n := <-friend.ch:
			for _, want := range []string{`"type":"timeline"`, `"itemID":"1"`, `"rootItemID":"1"`, `"sectionID":"1"`, `"state":5`} {
				if n.kind != "timeline" || !strings.Contains(string(n.ws), want) {
					t.Errorf("notice lacks %s: %s", want, n.ws)
				}
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("stale %v: the viewer was not told", stale)
		}
		if len(other.ch) != 0 {
			t.Error("another viewer was told")
		}
		b := open()
		for _, want := range []string{`videoCodec="hevc"`, `videoResolution="4k"`, `colorTrc="smpte2084"`, `colorPrimaries="bt2020"`,
			`chromaSubsampling="4:2:0"`, `DOVIPresent="1"`, `DOVIProfile="8"`, `displayTitle="4K DoVi/HDR10 (HEVC Main 10)"`,
			`audioChannelLayout="5.1(side)"`} {
			if !strings.Contains(b, want) {
				t.Errorf("missing %s", want)
			}
		}
	}
}

// Nothing is said when no release was found: the app would ask, and search,
// again and again.
func TestAppIsNotToldWithoutARelease(t *testing.T) {
	s := statusServer()
	cat := remoteMKV()
	cat.Movie(1).SetStream("", catalog.Placeholder(100))
	s.Catalog = cat
	s.Resolve = func(context.Context, *catalog.Movie) error { return errors.New("none") }
	l := &listener{owner: true, ch: make(chan notice, 1)}
	s.notifier.add(l)
	done := make(chan struct{})
	close(done)
	s.tellReady(httptest.NewRequest("GET", "/library/metadata/1", nil), cat.Movie(1), done, time.After(0))
	if len(l.ch) != 0 {
		t.Error("told of a release that was not found")
	}
}
