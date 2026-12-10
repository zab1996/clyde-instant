package stream

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestSlowConversionIsWarned(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)
	segs := make([]Segment, 8)
	for i := range segs {
		segs[i] = Segment{Start: float64(i * 6), Duration: 6}
	}
	s := &hlsSession{file: "/x/film.mkv", segs: segs, out: Output{Video: Video{Encoder: "vaapi", Height: 1080, HWDecode: true}}}
	s.noteWait(1, 9*time.Second) // starting up: expected
	s.noteWait(5, 4*time.Second) // keeping up
	if buf.Len() > 0 {
		t.Fatalf("no warning expected: %s", buf.String())
	}
	s.noteWait(6, 9*time.Second)
	if out := buf.String(); !strings.Contains(out, "slower than real time") || !strings.Contains(out, "h264_vaapi to H.264 1080p, decoded on the card") {
		t.Errorf("got %s", out)
	}
}

func TestCommandLineHidesTheLink(t *testing.T) {
	link := "https://debrid.example/d/abc/film.mkv?token=secret"
	got := commandLine([]string{"-i", link, "-vf", "scale=-2:1080,format=yuv420p", "-force_key_frames", "expr:if(isnan(x),1,0)"}, link)
	if strings.Contains(got, "secret") || !strings.Contains(got, "-i film.mkv") || !strings.Contains(got, "'expr:if(isnan(x),1,0)'") {
		t.Errorf("got %s", got)
	}
}
