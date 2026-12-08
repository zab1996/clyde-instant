package stream

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

// dolbyClip has a French AAC track first and an English Dolby 5.1 one after.
func dolbyClip(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	path := filepath.Join(t.TempDir(), "dolby.mkv")
	out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=300:sample_rate=48000", "-f", "lavfi", "-i", "sine=frequency=1000:sample_rate=48000", "-t", "60",
		"-map", "0", "-map", "1", "-map", "2", "-c:v", "libx264", "-preset", "ultrafast", "-g", "48", "-pix_fmt", "yuv420p",
		"-c:a:0", "aac", "-ac:a:0", "2", "-c:a:1", "eac3", "-ac:a:1", "6", path).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, out)
	}
	return path
}

type track struct {
	Codec    string `json:"codec_name"`
	Channels int    `json:"channels"`
	Start    string `json:"start_time"`
	Duration string `json:"duration"`
}

func (k track) start() float64 { f, _ := strconv.ParseFloat(k.Start, 64); return f }

func tracks(t *testing.T, path string) []track {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-show_streams", "-of", "json", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	var d struct{ Streams []track }
	if err := json.Unmarshal(out, &d); err != nil {
		t.Fatal(err)
	}
	return d.Streams
}

// The sound becomes AAC and stays with the picture, from the start and after
// seeking, which starts the copy again at a keyframe.
func TestConvertedSoundStaysWithThePicture(t *testing.T) {
	clip := dolbyClip(t)
	ctx := context.Background()
	audio := Audio{Index: 2, Convert: true, Channels: 6}
	h, err := NewHLS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	if err := h.Open(ctx, "s", clip, Output{Audio: audio}, 60); err != nil {
		t.Fatal(err)
	}
	segs, _ := h.SessionSegments("s")
	for _, n := range []int{0, 1, 2, 9, 10, 11, 4, 5, 6, 12, 13, 3, 4} {
		p, err := h.Segment(ctx, "s", n)
		if err != nil {
			t.Fatalf("segment %d: %v", n, err)
		}
		k := tracks(t, p)
		if len(k) != 2 || k[0].Codec != "h264" || k[1].Codec != "aac" || k[1].Channels != 6 {
			t.Fatalf("segment %d: %+v", n, k)
		}
		if d := math.Abs(k[0].start() - segs[n].Start); d > 0.15 {
			t.Errorf("segment %d: picture %.2f s off the playlist", n, d)
		}
		if d := k[1].start() - k[0].start(); math.Abs(d) > 0.15 {
			t.Errorf("segment %d: sound starts %.2f s from the picture", n, d)
		}
	}

	m, err := NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, at := range []float64{0, 25} {
		if err := m.Start("s", clip, Output{Audio: audio}, at); err != nil {
			t.Fatal(err)
		}
		start := make([]float64, 2)
		for rep := range 2 {
			head, err := m.Header(ctx, "s", rep)
			if err != nil {
				t.Fatal(err)
			}
			seg, err := m.Segment(ctx, "s", rep, int(at)/SegmentSeconds)
			if err != nil {
				t.Fatal(err)
			}
			a, _ := os.ReadFile(head)
			b, _ := os.ReadFile(seg)
			whole := filepath.Join(t.TempDir(), "x.mp4")
			if err := os.WriteFile(whole, append(a, b...), 0o600); err != nil {
				t.Fatal(err)
			}
			k := tracks(t, whole)
			if want := []string{"h264", "aac"}[rep]; len(k) != 1 || k[0].Codec != want {
				t.Fatalf("dash rep %d: %+v, want %s", rep, k, want)
			}
			start[rep] = k[0].start()
		}
		if d := start[1] - start[0]; math.Abs(d) > 0.15 {
			t.Errorf("dash from %v s: sound starts %.2f s from the picture", at, d)
		}
	}
}

// Without converting, the chosen track is copied as it is.
func TestChosenTrackIsCopied(t *testing.T) {
	clip := dolbyClip(t)
	h, err := NewHLS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	for i, want := range map[int]string{0: "aac", 1: "aac", 2: "eac3"} {
		id := strconv.Itoa(i)
		if err := h.Open(context.Background(), id, clip, Output{Audio: Audio{Index: i}}, 60); err != nil {
			t.Fatal(err)
		}
		p, err := h.Segment(context.Background(), id, 0)
		if err != nil {
			t.Fatal(err)
		}
		if k := tracks(t, p); len(k) != 2 || k[1].Codec != want {
			t.Errorf("track %d: %+v, want %s", i, k, want)
		}
	}
}
