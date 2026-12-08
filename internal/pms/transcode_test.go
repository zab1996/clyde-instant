package pms

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
	"github.com/zab1996/clyde-instant/internal/stream"
)

func hdrMovie() *catalog.Movie {
	m := &catalog.Movie{ID: 1, TMDBID: 603, Title: "The Matrix", Year: 1999}
	m.SetStream("http://debrid/x.mkv", &catalog.MediaInfo{Container: "mkv", DurationMs: 1000, BitrateK: 40000, Streams: []catalog.Stream{
		{Index: 0, Type: 1, Codec: "hevc", BitDepth: 10, Width: 3840, Height: 1600, ColorTrc: "smpte2084"},
		{Index: 1, Type: 2, Codec: "truehd", Language: "eng", Channels: 8},
	}})
	return m
}

func planFor(s *Server, query string, class compat.Class) playPlan {
	r := httptest.NewRequest("GET", "/video/:/transcode/universal/decision?"+query, nil)
	r = r.WithContext(context.WithValue(r.Context(), classKey{}, class))
	return s.plan(r, hdrMovie())
}

func TestPlanConvertsOnlyWhenNeeded(t *testing.T) {
	s := testServer()
	off := func() bool { return false }
	s.DirectPlayOnly = off
	s.VideoEncoder = func() string { return "nvidia" }

	// Original quality, an app that says it takes HEVC: copied.
	extra := "X-Plex-Client-Profile-Extra=" + "append-transcode-target-codec(type%3DvideoProfile%26context%3Dstreaming%26videoCodec%3Dh264%252Chevc%26audioCodec%3Daac%252Ceac3%252Ctruehd%26protocol%3Dhls)"
	if p := planFor(s, "protocol=hls&directPlay=0&directStream=1&"+extra, compat.Native); p.why != "" || p.out.Audio.Convert {
		t.Errorf("copy expected, got %q audio=%v", p.why, p.out.Audio.Convert)
	}
	// 720p 4 Mbps picked in the player: converted, scaled for the scope
	// picture, HDR to SDR, at most what was asked.
	p := planFor(s, "protocol=hls&directPlay=0&directStream=1&maxVideoBitrate=4000&videoResolution=1280x720&"+extra, compat.Native)
	if p.why == "" || p.video.Codec != "h264" || p.video.Height != 532 || p.video.Width != 1276 ||
		p.out.Video.BitrateK != 4000 || !p.out.Video.Tonemap || p.out.Video.Encoder != "nvidia" {
		t.Errorf("720p: %+v %+v why=%q", p.video, p.out.Video, p.why)
	}
	// An app that only takes H.264 and AAC: converted, at most 1080p.
	h264 := "X-Plex-Client-Profile-Extra=append-transcode-target-codec(type%3DvideoProfile%26videoCodec%3Dh264%26audioCodec%3Daac%26protocol%3Dhls)"
	p = planFor(s, "protocol=hls&directPlay=0&directStream=1&"+h264, compat.Native)
	if !strings.Contains(p.why, "hevc") || p.video.Height != 1080 || !p.out.Audio.Convert || p.audio.Codec != "aac" {
		t.Errorf("h264 app: %+v why=%q audio=%+v", p.video, p.why, p.audio)
	}
	// A bit-depth limit on HEVC.
	lim := "X-Plex-Client-Profile-Extra=add-limitation(scope%3DvideoCodec%26scopeName%3Dhevc%26type%3DupperBound%26name%3Dvideo.bitDepth%26value%3D8)"
	if p := planFor(s, "protocol=dash&directPlay=0&directStream=1&"+lim, compat.Native); !strings.Contains(p.why, "bitDepth") {
		t.Errorf("limit: why=%q", p.why)
	}
	// A browser cannot decode HEVC.
	if p := planFor(s, "protocol=dash&directPlay=0&directStream=1", compat.Browser); p.why == "" || !p.out.Audio.Convert {
		t.Errorf("browser: why=%q", p.why)
	}
	// A screen size alone is not a quality choice.
	if p := planFor(s, "protocol=hls&directPlay=0&directStream=1&videoResolution=1920x1080&"+extra, compat.Native); p.why != "" {
		t.Errorf("screen size converted: %q", p.why)
	}
	// Direct play only: nothing converted.
	s.DirectPlayOnly = func() bool { return true }
	if p := planFor(s, "protocol=hls&directPlay=0&directStream=0&maxVideoBitrate=2000", compat.Native); p.why != "" {
		t.Errorf("direct play only converted: %q", p.why)
	}
}

// From decision to a segment through the handlers: an HEVC 10-bit file played
// at 2 Mbps comes out as H.264.
func TestConvertedHLSEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	src := filepath.Join(t.TempDir(), "hevc.mkv")
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "14", "-c:v", "libx265", "-preset", "ultrafast",
		"-pix_fmt", "yuv420p10le", "-x265-params", "log-level=error", "-c:a", "ac3", src).CombinedOutput(); err != nil {
		t.Skipf("no libx265: %v %s", err, out)
	}
	ctx := context.Background()
	info, err := catalog.Probe(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	m := &catalog.Movie{ID: 1, TMDBID: 1, Title: "Clip", Year: 2020}
	m.SetStream(src, info)
	s := testServer()
	s.Catalog = catalog.New(m)
	s.DirectPlayOnly = func() bool { return false }
	if s.HLS, err = stream.NewHLS(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	defer s.HLS.Close()
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return rec
	}
	q := "?path=%2Flibrary%2Fmetadata%2F1&session=s1&protocol=hls&directPlay=0&directStream=1&maxVideoBitrate=300&videoResolution=640x360"
	dec := get("/video/:/transcode/universal/decision" + q).Body.String()
	if !strings.Contains(dec, `videoCodec="h264"`) || !strings.Contains(dec, `decision="transcode"`) {
		t.Fatalf("decision: %s", dec)
	}
	master := get("/video/:/transcode/universal/start.m3u8" + q).Body.String()
	if !strings.Contains(master, "avc1.640028") {
		t.Errorf("master: %s", master)
	}
	if pl := get("/video/:/transcode/universal/session/s1/base/index.m3u8").Body.String(); !strings.Contains(pl, "2.ts") {
		t.Errorf("playlist: %s", pl)
	}
	seg := filepath.Join(t.TempDir(), "1.ts")
	if err := os.WriteFile(seg, get("/video/:/transcode/universal/session/s1/base/1.ts").Body.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _ := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name", "-of", "csv=p=0", seg).Output()
	if got := strings.Fields(string(out)); len(got) < 2 || got[0] != "h264" || got[1] != "ac3" {
		t.Errorf("segment streams %v, want h264 and the AC3 copied (the app named no sound codecs)", got)
	}
}

// A player asking for 4 Mbps 720p gets a release that fits, untouched;
// without one, the original is converted, and the search is not repeated.
func TestSwapBeforeConverting(t *testing.T) {
	s := testServer()
	s.Catalog = catalog.New(hdrMovie())
	s.DirectPlayOnly = func() bool { return false }
	resolves := 0
	have := true
	s.Resolve = func(ctx context.Context, m *catalog.Movie) error {
		fit, ok := FitOf(ctx)
		if !ok {
			t.Error("resolve without a fit")
			return nil
		}
		resolves++
		if !have {
			return errors.New("nothing fits")
		}
		if fit.MaxBitrateK != 4000 || fit.MaxHeight != 720 {
			t.Errorf("fit %+v", fit)
		}
		m.SetStream("http://debrid/720p.mkv", &catalog.MediaInfo{Container: "mkv", DurationMs: 1000, BitrateK: 3500, Streams: []catalog.Stream{
			{Index: 0, Type: 1, Codec: "h264", BitDepth: 8, Width: 1280, Height: 536},
			{Index: 1, Type: 2, Codec: "aac", Language: "eng", Channels: 2},
		}})
		m.SetOrigin("Movie.720p.WEB.H264", "torbox")
		return nil
	}
	decide := func() string {
		req := httptest.NewRequest("GET", "/video/:/transcode/universal/decision?path=%2Flibrary%2Fmetadata%2F1&session=s&protocol=hls"+
			"&directPlay=0&directStream=0&maxVideoBitrate=4000&videoResolution=1280x720", nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Body.String()
	}
	body := decide()
	if !strings.Contains(body, `videoCodec="h264"`) || !strings.Contains(body, `height="536"`) {
		t.Fatalf("swap: %s", body)
	}
	if !strings.Contains(body, `decision="copy"`) || resolves != 1 {
		t.Errorf("the fitting release must be copied (resolves %d): %s", resolves, body)
	}
	decide()
	if resolves != 1 {
		t.Errorf("the swapped release was looked up again: %d", resolves)
	}
	if got := s.item(context.Background(), 1).Info().BitrateK; got != 40000 {
		t.Errorf("the original view changed: %d kbps", got)
	}

	// Nothing fits: converted, and not searched again right away.
	s2 := testServer()
	s2.Catalog = catalog.New(hdrMovie())
	s2.DirectPlayOnly, s2.Resolve = s.DirectPlayOnly, s.Resolve
	s, have, resolves = s2, false, 0
	if body := decide(); !strings.Contains(body, `streamType="1" codec="h264"`) || !strings.Contains(body, `decision="transcode"`) {
		t.Errorf("fallback: %s", body)
	}
	decide()
	if resolves != 1 {
		t.Errorf("a fit that found nothing was searched %d times", resolves)
	}
}
