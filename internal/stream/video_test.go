package stream

import (
	"context"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// probeVideo returns codec and height of a segment's video, and whether its
// first video packet is a keyframe.
func probeVideo(t *testing.T, path string) (codec string, height int, key bool) {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries",
		"stream=codec_name,height", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	f := strings.Split(strings.Fields(string(out))[0], ",")
	codec = f[0]
	height, _ = strconv.Atoi(f[1])
	out, err = exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries",
		"packet=flags", "-of", "csv=p=0", "-read_intervals", "%+#1", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	return codec, height, strings.HasPrefix(strings.TrimSpace(string(out)), "K")
}

func TestHLSConvertsVideo(t *testing.T) {
	clip := testClip(t)
	h, err := NewHLS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	ctx := context.Background()
	out := Output{Video: Video{Encoder: "cpu", Height: 120, BitrateK: 300}}
	if err := h.Open(ctx, "s", clip, out, 30); err != nil {
		t.Fatal(err)
	}
	segs, _ := h.SessionSegments("s")
	if len(segs) != 5 || segs[1].Start != 6 {
		t.Fatalf("converted video must use the fixed grid, got %v", segs)
	}
	// In order, then a seek ahead and back: every segment starts on a
	// keyframe where the playlist says.
	for _, n := range []int{0, 1, 3, 4, 2} {
		path, err := h.Segment(ctx, "s", n)
		if err != nil {
			t.Fatalf("segment %d: %v", n, err)
		}
		codec, height, key := probeVideo(t, path)
		if codec != "h264" || height != 120 || !key {
			t.Errorf("segment %d: %s %dp keyframe=%v", n, codec, height, key)
		}
		if got := videoStart(t, path); math.Abs(got-segs[n].Start) > 0.1 {
			t.Errorf("segment %d starts at %.3f, playlist says %.3f", n, got, segs[n].Start)
		}
	}
}

func TestDASHConvertsVideo(t *testing.T) {
	clip := testClip(t)
	m, err := NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	out := Output{Video: Video{Encoder: "cpu", Height: 120, BitrateK: 300}}
	if err := m.Start("s", clip, out, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Header(context.Background(), "s", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Segment(context.Background(), "s", 0, 2); err != nil {
		t.Fatal(err)
	}
}

func TestVideoArgs(t *testing.T) {
	if got := strings.Join(Video{}.args(), " "); got != "-c:v copy" {
		t.Errorf("copy: %s", got)
	}
	v := Video{Encoder: "vaapi", Height: 720, BitrateK: 4000, Tonemap: true, KeyEvery: 6}
	got := strings.Join(Output{Video: v}.args(), " ")
	for _, want := range []string{"scale=-2:720,zscale=t=linear", "format=nv12,hwupload", "-c:v h264_vaapi", "-b:v 4000k", "floor(t/6)"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if b := (Output{Video: v}).before(); len(b) != 2 || b[1] != VAAPIDevice {
		t.Errorf("before: %v", b)
	}
	if s := (Output{Audio: Audio{Convert: true}, Video: v}).seek(5); len(s) != 2 {
		t.Errorf("converted video must seek exactly: %v", s)
	}
}
