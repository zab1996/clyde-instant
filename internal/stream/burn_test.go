package stream

import (
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A subtitle drawn into a converted Matroska stream, from a file and from the
// input's own picture subtitle track (PGS),
// from the start and from an offset: ffmpeg accepts each command and the
// picture changes where the subtitle shows.
func TestBurnSubtitles(t *testing.T) {
	clip := testClip(t)
	dir := t.TempDir()
	srt := []byte("1\n00:00:00,000 --> 00:00:30,000\nHELLO THERE BIG TEXT\n")
	file, err := SubtitleFile(srt)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(file, " ':\\,") {
		t.Fatalf("unsafe subtitle path %q", file)
	}
	supPath := filepath.Join(dir, "in.sup")
	os.WriteFile(supPath, pgsBox(320, 240, 40, 160, 240, 40, 0, 10.5), 0o644)
	withSubs := filepath.Join(dir, "subs.mkv")
	if out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-i", clip, "-i", supPath,
		"-map", "0", "-map", "1", "-c", "copy", withSubs).CombinedOutput(); err != nil {
		t.Fatalf("making the PGS clip: %v\n%s", err, out)
	}

	frame := func(name string, out Output, input string, offset float64) []byte {
		t.Helper()
		args := MatroskaArgs(input, out, offset, false)
		args = args[:len(args)-1] // pipe:1
		target := filepath.Join(dir, name+".mkv")
		if out, err := exec.Command("ffmpeg", append(append(args[:0:0], args...), "-t", "2", "-y", target)...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s\n%q", name, err, out, args)
		}
		png := filepath.Join(dir, name+".raw")
		if out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-ss", "1", "-i", target, "-frames:v", "1",
			"-f", "rawvideo", "-pix_fmt", "gray", "-y", png).CombinedOutput(); err != nil {
			t.Fatalf("%s frame: %v\n%s", name, err, out)
		}
		b, _ := os.ReadFile(png)
		return b
	}
	plain := Output{Video: Video{Encoder: "cpu", Height: 240}}
	text := Output{Video: Video{Encoder: "cpu", Height: 240, Burn: &Burn{File: file}}}
	image := Output{Video: Video{Encoder: "cpu", Height: 240, Burn: &Burn{Stream: 2}}}
	// Started later without -copyts and with copied sound, ffmpeg 6 and 7
	// draw picture subtitles up to 2 s late; HLS and DASH (-copyts) are on
	// time. The sound is converted here to test the drawing itself.
	imageLater := image
	imageLater.Audio.Convert = true
	base := frame("plain", plain, clip, 0)
	for _, tc := range []struct {
		name   string
		out    Output
		input  string
		offset float64
	}{
		{"text", text, clip, 0},
		{"text-offset", text, clip, 10},
		{"image", image, withSubs, 0},
		{"image-offset", imageLater, withSubs, 10},
	} {
		got := frame(tc.name, tc.out, tc.input, tc.offset)
		ref := base
		if tc.offset > 0 {
			p := plain
			p.Audio = tc.out.Audio
			ref = frame("plain-offset", p, clip, tc.offset)
		}
		if len(got) != len(ref) {
			t.Fatalf("%s: frame size %d, plain %d", tc.name, len(got), len(ref))
		}
		diff := 0
		for i := range got {
			if d := int(got[i]) - int(ref[i]); d > 40 || d < -40 {
				diff++
			}
		}
		if diff < 200 {
			t.Errorf("%s: only %d pixels differ from the plain picture: no subtitle drawn", tc.name, diff)
		}
	}
}

// pgsBox is a PGS subtitle (.sup) on a w x h screen: a white bw x bh box at
// x, y shown at each time in at (seconds), each for 9 s. A stream started
// later than one shows the next, as with films' subtitles.
func pgsBox(w, h, x, y, bw, bh int, at ...float64) []byte {
	var out []byte
	seg := func(pts float64, typ byte, data []byte) {
		hd := make([]byte, 13)
		copy(hd, "PG")
		binary.BigEndian.PutUint32(hd[2:], uint32(pts*90000))
		hd[10] = typ
		binary.BigEndian.PutUint16(hd[11:], uint16(len(data)))
		out = append(append(out, hd...), data...)
	}
	u16 := func(v int) []byte { return []byte{byte(v >> 8), byte(v)} }
	cat := func(parts ...[]byte) []byte {
		var b []byte
		for _, p := range parts {
			b = append(b, p...)
		}
		return b
	}
	window := cat([]byte{1, 0}, u16(x), u16(y), u16(bw), u16(bh))
	var rle []byte
	for i := 0; i < bh; i++ {
		rle = append(rle, 0, 0xC0|byte(bw>>8), byte(bw), 1, 0, 0)
	}
	n := len(rle) + 4
	for k, from := range at {
		comp := 2 * k
		seg(from, 0x16, cat(u16(w), u16(h), []byte{0x10}, u16(comp), []byte{0x80, 0, 0, 1}, u16(0), []byte{0, 0}, u16(x), u16(y)))
		seg(from, 0x17, window)
		seg(from, 0x14, []byte{0, 0, 1, 235, 128, 128, 255})
		seg(from, 0x15, cat(u16(0), []byte{0, 0xC0, byte(n >> 16), byte(n >> 8), byte(n)}, u16(bw), u16(bh), rle))
		seg(from, 0x80, nil)
		seg(from+9, 0x16, cat(u16(w), u16(h), []byte{0x10}, u16(comp+1), []byte{0, 0, 0, 0}))
		seg(from+9, 0x17, window)
		seg(from+9, 0x80, nil)
	}
	return out
}

// MP4's mov_text cannot be copied into Matroska; odd text codecs are not
// written out beside HLS segments.
func TestSubtitleCodecsForStreams(t *testing.T) {
	args := strings.Join(MatroskaArgs("f.mp4", Output{CopySub: 2, CopySubToSRT: true}, 0, false), " ")
	if !strings.Contains(args, "-map 0:2 -c:s srt") {
		t.Errorf("%s", args)
	}
	for c, want := range map[string]bool{"subrip": true, "ass": true, "mov_text": true, "hdmv_pgs_subtitle": false, "eia_608": false, "hdmv_text_subtitle": false} {
		if TeeableSubtitle(c) != want {
			t.Errorf("%s: %v", c, !want)
		}
	}
}
