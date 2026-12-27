package stream

import (
	"bytes"
	"context"
	"log/slog"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestSegmentsGroupKeyframes(t *testing.T) {
	segs := Segments([]float64{0, 2, 4, 6, 8, 10.5}, 12)
	want := []Segment{{0, 4}, {4, 4}, {8, 4}}
	if len(segs) != len(want) {
		t.Fatalf("got %v, want %v", segs, want)
	}
	for i := range want {
		if math.Abs(segs[i].Start-want[i].Start) > 1e-9 || math.Abs(segs[i].Duration-want[i].Duration) > 1e-9 {
			t.Fatalf("segment %d: got %v, want %v", i, segs[i], want[i])
		}
	}
	if !strings.Contains(Playlist(segs), "#EXT-X-ENDLIST") {
		t.Error("VOD playlist must end with ENDLIST")
	}
}

// videoStart returns the first video timestamp in a TS segment.
func videoStart(t *testing.T, path string) float64 {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries",
		"packet=pts_time", "-of", "csv=p=0", "-read_intervals", "%+#1", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	v, err := strconv.ParseFloat(strings.Trim(strings.TrimSpace(strings.Split(string(out), "\n")[0]), ","), 64)
	if err != nil {
		t.Fatalf("parse %q: %v", out, err)
	}
	return v
}

func TestHLSSegmentsStartWhereThePlaylistSays(t *testing.T) {
	clip := testClip(t)
	h, err := NewHLS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := h.Open(ctx, "s1", clip, Output{}, 30); err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	segs, _ := h.SessionSegments("s1")
	if len(segs) < 6 {
		t.Fatalf("expected a 30 s clip with 2 s keyframes to give >= 6 segments, got %v", segs)
	}

	// Sequential playback, then a seek far ahead, then a seek back.
	for _, n := range []int{0, 1, 2, len(segs) - 2, 1, 3, 4, 2, 3, 4, 5} {
		path, err := h.Segment(ctx, "s1", n)
		if err != nil {
			t.Fatalf("segment %d: %v", n, err)
		}
		// TS timestamps may carry a small constant offset; compare to plan.
		if got := videoStart(t, path); math.Abs(got-segs[n].Start) > 0.1 {
			t.Errorf("segment %d starts at %.3f, playlist says %.3f", n, got, segs[n].Start)
		}
	}
}

func TestLogsHideTokens(t *testing.T) {
	if got := logName("https://cdn.example/dld/abc?token=SECRET"); got != "abc" {
		t.Errorf("logName = %q", got)
	}
	var out bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(old)
	_, _ = (&ffmpegLog{}).Write([]byte("Error opening https://x/SECRET/y?token=SECRET&a=1\n"))
	if got := out.String(); strings.Contains(got, "SECRET") || !strings.Contains(got, "Error opening") {
		t.Errorf("ffmpeg message: %s", got)
	}
}

// A subtitle the run cannot write out (here: asked to make SRT of the sound
// track) must not take the picture down: the run is retried without it, and
// Cues says there are none.
func TestHLSGoesOnWithoutAFailedSubtitle(t *testing.T) {
	clip := testClip(t)
	h, err := NewHLS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	ctx := context.Background()
	if err := h.Open(ctx, "s1", clip, Output{TeeSub: 1}, 30); err != nil {
		t.Fatal(err)
	}
	path, err := h.Segment(ctx, "s1", 0)
	if err != nil {
		t.Fatalf("segment with a failing subtitle output: %v", err)
	}
	if got := videoStart(t, path); got > 0.1 {
		t.Errorf("segment 0 starts at %.3f", got)
	}
	if _, ok := h.Cues(ctx, "s1", 0); ok {
		t.Error("cues offered after the subtitle output was dropped")
	}
}
