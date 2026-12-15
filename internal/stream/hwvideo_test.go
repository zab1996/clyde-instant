package stream

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Decoding and scaling stay on the card; HDR is turned to SDR there too.
func TestHardwareChains(t *testing.T) {
	cases := []struct {
		v           Video
		input, want string
	}{
		{Video{Encoder: "vaapi", Height: 1080, HWDecode: true},
			"-hwaccel vaapi -hwaccel_device va -hwaccel_output_format vaapi", "scale_vaapi=w=-2:h=1080:format=nv12"},
		{Video{Encoder: "vaapi", Height: 1080, HWDecode: true, Tonemap: true},
			"-hwaccel_output_format vaapi", "scale_vaapi=w=-2:h=1080:format=p010le,tonemap_vaapi=format=nv12:t=bt709:m=bt709:p=bt709"},
		{Video{Encoder: "nvidia", Height: 1080, HWDecode: true},
			"-hwaccel cuda -hwaccel_output_format cuda", "scale_cuda=w=-2:h=1080:format=yuv420p"},
		{Video{Encoder: "nvidia", Height: 1080, HWDecode: true, Tonemap: true},
			"-init_hw_device opencl=ocl -filter_hw_device ocl", "scale_cuda=w=-2:h=1080:format=p010le,hwdownload,format=p010le,hwupload,tonemap_opencl="},
		{Video{Encoder: "nvidia", HWDecode: true}, "-hwaccel cuda", "scale_cuda=format=yuv420p"},
		// The processor encoder, and a source cards do not decode, are as before.
		{Video{Encoder: "cpu", Height: 1080, HWDecode: true}, "", "scale=-2:1080,format=yuv420p"},
		{Video{Encoder: "vaapi", Height: 1080}, "-vaapi_device", "scale=-2:1080,format=nv12,hwupload"},
	}
	for _, c := range cases {
		in := strings.Join(c.v.inputArgs(), " ")
		if !strings.Contains(in, c.input) || (c.input == "" && in != "") {
			t.Errorf("%+v: input %q, want %q", c.v, in, c.input)
		}
		if f := c.v.filter(); !strings.HasPrefix(f, c.want) {
			t.Errorf("%+v: filter %q, want %q", c.v, f, c.want)
		}
	}
	if !HWDecodes("hevc") || !HWDecodes("h264") || HWDecodes("av1") || HWDecodes("mpeg4") {
		t.Error("HWDecodes")
	}
}

// nvidiaHere skips a test unless this machine's ffmpeg reaches an NVIDIA card.
func nvidiaHere(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("nvidia-smi"); err != nil {
		t.Skip("no NVIDIA card")
	}
	if err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24",
		"-t", "0.2", "-c:v", "h264_nvenc", "-f", "null", "-").Run(); err != nil {
		t.Skip("ffmpeg cannot use the NVIDIA card here")
	}
}

func makeClip(t *testing.T, name string, codec ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	args := append([]string{"-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24:duration=14",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=14"}, codec...)
	if out, err := exec.Command("ffmpeg", append(args, "-c:a", "aac", path)...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, out)
	}
	return path
}

func TestHLSDecodesHDROnTheCard(t *testing.T) {
	nvidiaHere(t)
	clip := makeClip(t, "hdr.mkv", "-vf", "format=yuv420p10le,setparams=color_trc=smpte2084:color_primaries=bt2020:colorspace=bt2020nc",
		"-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "log-level=none",
		"-color_trc", "smpte2084", "-color_primaries", "bt2020", "-colorspace", "bt2020nc")
	h, err := NewHLS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	out := Output{Video: Video{Encoder: "nvidia", Height: 240, BitrateK: 500, Tonemap: true, HWDecode: true}}
	if err := h.Open(context.Background(), "s", clip, out, 14); err != nil {
		t.Fatal(err)
	}
	path, err := h.Segment(context.Background(), "s", 1)
	if err != nil {
		t.Fatal(err)
	}
	if codec, height, key := probeVideo(t, path); codec != "h264" || height != 240 || !key {
		t.Errorf("segment: %s %dp keyframe=%v", codec, height, key)
	}
	h.mu.Lock()
	s := h.sessions["s"]
	h.mu.Unlock()
	if !s.out.Video.HWDecode {
		t.Error("an HEVC file the card decodes must not fall back to the processor")
	}
}

// A file the card cannot decode (here FFV1: the CUDA decoder hands it back
// as ordinary frames, which scale_cuda refuses) still plays: decoded on the
// processor, encoded on the card.
func TestHLSFallsBackToProcessorDecoding(t *testing.T) {
	nvidiaHere(t)
	clip := makeClip(t, "ffv1.mkv", "-c:v", "ffv1")
	h, err := NewHLS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	out := Output{Video: Video{Encoder: "nvidia", Height: 240, BitrateK: 500, HWDecode: true}}
	if err := h.Open(context.Background(), "s", clip, out, 14); err != nil {
		t.Fatal(err)
	}
	path, err := h.Segment(context.Background(), "s", 0)
	if err != nil {
		t.Fatal(err)
	}
	if codec, height, _ := probeVideo(t, path); codec != "h264" || height != 240 {
		t.Errorf("segment: %s %dp", codec, height)
	}
	h.mu.Lock()
	s := h.sessions["s"]
	h.mu.Unlock()
	if s.out.Video.HWDecode {
		t.Error("the session should have switched to processor decoding")
	}
}

// The Matroska stream (Plex desktop apps) decodes on the card, and falls
// back to the processor for a file the card cannot decode.
func TestMatroskaOnTheCardAndBack(t *testing.T) {
	nvidiaHere(t)
	for _, c := range []struct {
		name  string
		codec []string
	}{{"hevc.mkv", []string{"-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "log-level=none"}}, {"ffv1.mkv", []string{"-c:v", "ffv1"}}} {
		clip := makeClip(t, c.name, c.codec...)
		var buf bytes.Buffer
		out := Output{Video: Video{Encoder: "nvidia", Height: 240, BitrateK: 500, HWDecode: true}}
		if err := ServeMatroska(context.Background(), &buf, nil, clip, out, 4, false); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		f := filepath.Join(t.TempDir(), "out.mkv")
		os.WriteFile(f, buf.Bytes(), 0o644)
		if codec, height, _ := probeVideo(t, f); codec != "h264" || height != 240 {
			t.Errorf("%s: %s %dp", c.name, codec, height)
		}
	}
}
