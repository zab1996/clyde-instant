package pms

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/stream"
)

// One line says who plays what, what they asked for and what the server
// does, so a shared log answers "why was it slow/converted" on its own.
func TestPlayIsDescribedOnce(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)

	m := &catalog.Movie{ID: 10_000_001, Title: "Black Mirror"}
	m.SetStream("http://x/f.mkv", &catalog.MediaInfo{Container: "mkv", Size: 6 << 30, BitrateK: 20000, Streams: []catalog.Stream{
		{Type: 1, Codec: "hevc", Profile: "main 10", Width: 3840, Height: 2160, BitDepth: 10, FrameRate: 23.976, ColorTrc: "smpte2084"},
		{Type: 2, Codec: "eac3", Channels: 6, Language: "eng"},
	}})
	m.SetOrigin("Black.Mirror.2160p.WEB.H265-X", "usenet")
	r := httptest.NewRequest("GET", "/video/:/transcode/universal/decision?maxVideoBitrate=8000&videoResolution=1920x1080&directPlay=0&X-Plex-Product=Plex%20for%20Mac&X-Plex-Client-Identifier=c1", nil)
	p := playPlan{why: "the app asked for at most 8000 kbps", out: stream.Output{Video: stream.Video{Encoder: "vaapi", Height: 1080, HWDecode: true, Tonemap: true}}}
	s := &Server{}
	s.logPlay(r, m, "Convert", &p)
	s.logPlay(r, m, "Convert", &p) // a seek: not again
	out := buf.String()
	if strings.Count(out, "msg=playback") != 1 {
		t.Fatalf("want one line, got:\n%s", out)
	}
	for _, want := range []string{`client="Plex for Mac"`, "asked_max_kbps=8000", "asked_resolution=1920x1080", "encoder=vaapi",
		"gpu_decode=true", "hdr_to_sdr=true", `why="the app asked for at most 8000 kbps"`, "HDR10/PQ", "3840x2160 10-bit",
		"provider=usenet", `audio="eac3 6ch eng"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in %s", want, out)
		}
	}
}

// A file read says how much went out and how fast.
func TestBigResponsesLogTheirSpeed(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)
	h := logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusPartialContent)
		w.Write(make([]byte, 3<<20))
	}))
	r := httptest.NewRequest("GET", "/library/parts/1/2/file.mkv", nil)
	r.Header.Set("Range", "bytes=100-")
	h.ServeHTTP(httptest.NewRecorder(), r)
	if out := buf.String(); !strings.Contains(out, "mb=3.0") || !strings.Contains(out, "mbps=") || !strings.Contains(out, `range="bytes=100-"`) {
		t.Errorf("got %s", out)
	}
}
