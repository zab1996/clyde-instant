package stream

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// testClip writes a 30 s H.264/AAC MKV with a keyframe every 2 s.
func testClip(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	path := filepath.Join(t.TempDir(), "clip.mkv")
	out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "30",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "48", "-pix_fmt", "yuv420p", "-c:a", "aac", path).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, out)
	}
	return path
}

func TestSessionServesHeaderAndSegments(t *testing.T) {
	clip := testClip(t)
	m, err := NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := m.Start("s1", clip, Output{}, 0); err != nil {
		t.Fatal(err)
	}
	defer m.Stop("s1")

	for rep := 0; rep <= 1; rep++ {
		h, err := m.Header(ctx, "s1", rep)
		if err != nil {
			t.Fatalf("rep %d header: %v", rep, err)
		}
		if st, err := os.Stat(h); err != nil || st.Size() == 0 {
			t.Fatalf("rep %d header empty", rep)
		}
		for n := 0; n < 3; n++ {
			if _, err := m.Segment(ctx, "s1", rep, n); err != nil {
				t.Fatalf("rep %d segment %d: %v", rep, n, err)
			}
		}
	}
}

func TestSeekRenumbersFromOffset(t *testing.T) {
	clip := testClip(t)
	m, err := NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := m.Start("s1", clip, Output{}, 20); err != nil {
		t.Fatal(err)
	}
	defer m.Stop("s1")

	// PMS numbers segments from offset/5, so 20 s starts at segment 4.
	if _, err := m.Segment(ctx, "s1", 0, 4); err != nil {
		t.Fatalf("first segment after seek: %v", err)
	}
	if _, err := m.Segment(ctx, "s1", 0, 3); err != nil {
		t.Errorf("rewind to before the seek point: %v", err)
	}
	if _, err := m.Segment(ctx, "missing", 0, 4); err != ErrNoSession {
		t.Errorf("unknown session: got %v", err)
	}
}
