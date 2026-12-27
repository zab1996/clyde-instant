package pms

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/stream"
)

// Apple TV on a direct stream with Direct play only on (scumball's server):
// the file is copied, and the picked English track of the file comes as a
// WebVTT rendition in the HLS stream, timed on the segments' clock.
func TestAppleTVSubtitleRendition(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	srt := filepath.Join(dir, "en.srt")
	os.WriteFile(srt, []byte("1\n00:00:01,000 --> 00:00:02,000\nEarly line\n\n2\n00:00:09,000 --> 00:00:10,500\nLate line\n"), 0o644)
	src := filepath.Join(dir, "clip.mkv")
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-i", srt, "-t", "14", "-map", "0:v", "-map", "1:a", "-map", "2:s",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "48", "-c:a", "aac", "-c:s", "srt", "-metadata:s:s:0", "language=eng", src).CombinedOutput(); err != nil {
		t.Skipf("ffmpeg: %v %s", err, out)
	}
	info, err := catalog.Probe(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	m := &catalog.Movie{ID: 1, TMDBID: 1, Title: "Clip", Year: 2020}
	m.SetStream(src, info)
	s := testServer()
	s.Catalog = catalog.New(m)
	s.DirectPlayOnly = func() bool { return true }
	if s.HLS, err = stream.NewHLS(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	defer s.HLS.Close()
	tv := []string{"X-Plex-Product", "Plex", "X-Plex-Platform", "tvOS"}
	call := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("X-Plex-Token", "t")
		for i := 0; i < len(tv); i += 2 {
			req.Header.Set(tv[i], tv[i+1])
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return rec
	}
	sub := -1
	for i, st := range info.Streams {
		if st.Type == 3 {
			sub = childID(m, i+1)
		}
	}
	call("PUT", fmt.Sprintf("/library/parts/1?subtitleStreamID=%d", sub))
	q := "?path=%2Flibrary%2Fmetadata%2F1&session=tv1&protocol=hls&directPlay=0&directStream=1"
	if dec := call("GET", "/video/:/transcode/universal/decision"+q).Body.String(); !strings.Contains(dec, `generalDecisionCode="1001"`) {
		t.Fatalf("decision: %s", dec)
	}
	master := call("GET", "/video/:/transcode/universal/start.m3u8"+q).Body.String()
	if !strings.Contains(master, `#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",NAME="English",LANGUAGE="en",DEFAULT=YES`) ||
		!strings.Contains(master, `SUBTITLES="subs"`) {
		t.Fatalf("master: %s", master)
	}
	pl := call("GET", "/video/:/transcode/universal/session/tv1/subs/index.m3u8").Body.String()
	if !strings.Contains(pl, "0.vtt") || strings.Contains(pl, ".ts") {
		t.Fatalf("subtitle playlist: %s", pl)
	}
	segs, _ := s.HLS.SessionSegments("tv1")
	last := 0 // the segment the late line (9 s) falls in
	for i, sg := range segs {
		if sg.Start <= 9 {
			last = i
		}
	}
	call("GET", "/video/:/transcode/universal/session/tv1/base/0.ts") // players fetch picture and subtitles side by side
	first := call("GET", "/video/:/transcode/universal/session/tv1/subs/0.vtt").Body.String()
	late := call("GET", "/video/:/transcode/universal/session/tv1/subs/"+strconv.Itoa(last)+".vtt").Body.String()
	if !strings.Contains(first, "Early line") || strings.Contains(first, "Late line") || !strings.Contains(late, "Late line") ||
		!strings.Contains(first, "X-TIMESTAMP-MAP=MPEGTS:0,") {
		t.Fatalf("segments (%d): %q / %q", len(segs), first, late)
	}
	// The cues are placed on MPEG-TS time 0 = the title's start: the video
	// segments must be on that clock too.
	ts := filepath.Join(t.TempDir(), "seg.ts")
	os.WriteFile(ts, call("GET", "/video/:/transcode/universal/session/tv1/base/"+strconv.Itoa(last)+".ts").Body.Bytes(), 0o644)
	out, _ := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=start_time", "-of", "csv=p=0", ts).Output()
	got, err := strconv.ParseFloat(regexp.MustCompile(`[\d.]+`).FindString(string(out)), 64)
	if err != nil || got < segs[last].Start-0.1 || got > segs[last].Start+0.2 {
		t.Errorf("segment %d starts at %q, want %.3f on the title's clock", last, out, segs[last].Start)
	}
}
