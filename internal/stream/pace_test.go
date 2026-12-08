package stream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// longClip is ten minutes with a keyframe every second.
func longClip(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	path := filepath.Join(t.TempDir(), "long.mkv")
	// Noise makes it large enough that a copy takes a moment.
	out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=10",
		"-f", "lavfi", "-i", "sine=sample_rate=48000", "-t", "600", "-c:v", "libx264", "-preset", "ultrafast", "-g", "10",
		"-b:v", "1M", "-pix_fmt", "yuv420p", "-c:a", "aac", path).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, out)
	}
	return path
}

// slowly serves path a little at a time, as a network does.
func slowly(t *testing.T, path string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(&slowWriter{w}, r, path)
	}))
	t.Cleanup(srv.CloseClientConnections)
	return srv.URL + "/long.mkv"
}

type slowWriter struct{ http.ResponseWriter }

func (s *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(2 * time.Millisecond)
	return s.ResponseWriter.Write(p)
}

func count(t *testing.T, pattern string) int {
	t.Helper()
	f, err := filepath.Glob(pattern)
	if err != nil {
		t.Fatal(err)
	}
	return len(f)
}

// A whole viewing, with a rewind, never has more than a few minutes on disk.
func TestOnlyAFewMinutesAreOnDisk(t *testing.T) {
	url := slowly(t, longClip(t))
	ctx := context.Background()
	const limit = behindSegments + aheadSegments + 40 // some are written between two looks

	t.Run("hls", func(t *testing.T) {
		dir := t.TempDir()
		h, err := NewHLS(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		if err := h.Open(ctx, "s", url, Output{}, 600); err != nil {
			t.Fatal(err)
		}
		files := filepath.Join(dir, "*", "*.ts")
		if _, err := h.Segment(ctx, "s", 0); err != nil {
			t.Fatal(err)
		}
		settled := false
		for range 40 {
			before := count(t, files)
			time.Sleep(3 * paceEvery)
			if settled = count(t, files) == before; settled {
				break
			}
		}
		if c := count(t, files); !settled || c > limit {
			t.Errorf("not paused: %d of 100 segments written with one asked for", c)
		}
		for _, n := range append(seq(1, 98), 10, 11) {
			p, err := h.Segment(ctx, "s", n)
			if err != nil {
				t.Fatalf("segment %d: %v", n, err)
			}
			if st, err := os.Stat(p); err != nil || st.Size() == 0 {
				t.Fatalf("segment %d: %v", n, err)
			}
			if c := count(t, files); c > limit {
				t.Fatalf("%d segments on disk at %d", c, n)
			}
		}
	})
	t.Run("dash", func(t *testing.T) {
		dir := t.TempDir()
		m, err := NewManager(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		if err := m.Start("s", url, Output{}, 0); err != nil {
			t.Fatal(err)
		}
		for _, n := range append(seq(0, 110), 10, 11, 9) {
			for rep := range 2 {
				p, err := m.Segment(ctx, "s", rep, n)
				if err != nil {
					t.Fatalf("rep %d segment %d: %v", rep, n, err)
				}
				if st, err := os.Stat(p); err != nil || st.Size() == 0 {
					t.Fatalf("rep %d segment %d: %v", rep, n, err)
				}
			}
			if _, err := m.Header(ctx, "s", 0); err != nil {
				t.Fatalf("header at %d: %v", n, err)
			}
			if c := count(t, filepath.Join(dir, "*", "chunk-0-*.m4s")); c > limit {
				t.Fatalf("%d segments on disk at %d", c, n)
			}
		}
	})
}

func seq(from, to int) []int {
	var out []int
	for i := from; i <= to; i++ {
		out = append(out, i)
	}
	return out
}

// The other side hangs up on a read that was paused; the copy goes on.
func TestCopySurvivesACutConnection(t *testing.T) {
	clip := longClip(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(&slowWriter{w}, r, clip)
	}))
	defer srv.Close()
	h, err := NewHLS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	ctx := context.Background()
	if err := h.Open(ctx, "s", srv.URL+"/long.mkv", Output{}, 600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Segment(ctx, "s", 0); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * paceEvery)
	srv.CloseClientConnections()
	for _, n := range seq(1, 97) {
		if _, err := h.Segment(ctx, "s", n); err != nil {
			t.Fatalf("segment %d after the cut: %v", n, err)
		}
	}
}
