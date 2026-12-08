package stream

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Output is how a session writes its one video and one sound track.
type Output struct {
	Audio Audio
	Video Video
}

// Video says how the picture is written: copied (the zero value) or
// converted to H.264 for a client that cannot play it or asked for less.
type Video struct {
	Encoder  string // "" copies; else Encoders' names: "cpu", "nvidia", "vaapi"
	Height   int    // scaled down to this height; 0 keeps it
	BitrateK int    // target bitrate
	Tonemap  bool   // HDR source: convert to SDR colours
	// KeyEvery is the segment length: a keyframe is forced at every multiple
	// of it (source time), so segments can be cut there.
	KeyEvery float64
}

// Encoders are the video encoders a server can use, by setting name.
var Encoders = map[string]string{
	"cpu":    "libx264",
	"nvidia": "h264_nvenc",
	"vaapi":  "h264_vaapi",
}

// VAAPIDevice is the render device VAAPI encodes on.
const VAAPIDevice = "/dev/dri/renderD128"

// Converts reports a video conversion.
func (v Video) Converts() bool { return v.Encoder != "" }

// inputArgs come before -i.
func (v Video) inputArgs() []string {
	if v.Encoder == "vaapi" {
		return []string{"-vaapi_device", VAAPIDevice}
	}
	return nil
}

// filter is the -vf chain: scale, HDR to SDR, and the pixel format the
// encoder takes.
func (v Video) filter() string {
	var f []string
	if v.Height > 0 {
		f = append(f, "scale=-2:"+strconv.Itoa(v.Height))
	}
	if v.Tonemap {
		f = append(f, "zscale=t=linear:npl=100", "format=gbrpf32le", "zscale=p=bt709",
			"tonemap=tonemap=hable:desat=0", "zscale=t=bt709:m=bt709:r=tv")
	}
	if v.Encoder == "vaapi" {
		return strings.Join(append(f, "format=nv12", "hwupload"), ",")
	}
	return strings.Join(append(f, "format=yuv420p"), ",")
}

func (v Video) args() []string {
	if !v.Converts() {
		return []string{"-c:v", "copy"}
	}
	enc := Encoders[v.Encoder]
	if enc == "" {
		enc = Encoders["cpu"]
	}
	out := []string{"-vf", v.filter(), "-c:v", enc}
	switch enc {
	case "libx264":
		out = append(out, "-preset", "veryfast", "-profile:v", "high", "-sc_threshold", "0")
	case "h264_nvenc":
		out = append(out, "-preset", "p4", "-profile:v", "high", "-forced-idr", "1")
	case "h264_vaapi":
		out = append(out, "-profile:v", "high")
	}
	if v.BitrateK > 0 {
		b := strconv.Itoa(v.BitrateK) + "k"
		out = append(out, "-b:v", b, "-maxrate", b, "-bufsize", strconv.Itoa(2*v.BitrateK)+"k")
	}
	if v.KeyEvery > 0 {
		k := strconv.FormatFloat(v.KeyEvery, 'f', -1, 64)
		// A keyframe at the first frame, then at the first frame past each
		// multiple of k: no drift, so segment cuts always find theirs.
		out = append(out, "-force_key_frames",
			"expr:if(isnan(prev_forced_t),1,gte(floor(t/"+k+"),floor(prev_forced_t/"+k+")+1))")
	}
	return out
}

// args maps the tracks and says how each is written.
func (o Output) args() []string {
	track := "0:a:0"
	if o.Audio.Index > 0 {
		track = "0:" + strconv.Itoa(o.Audio.Index)
	}
	out := append([]string{"-map", "0:v:0", "-map", track}, o.Video.args()...)
	return append(out, o.Audio.codecArgs()...)
}

// seek is the option for starting at a time. Copied video starts at the
// keyframe before it, so converted sound must not start exactly there
// (-noaccurate_seek); converted video starts exactly there, sound with it.
func (o Output) seek(at float64) []string {
	out := []string{"-ss", strconv.FormatFloat(at, 'f', 3, 64)}
	if o.Audio.Convert && !o.Video.Converts() {
		out = append(out, "-noaccurate_seek")
	}
	return out
}

// before are the options that go before the input.
func (o Output) before() []string { return o.Video.inputArgs() }

// TestEncoder converts two seconds of a test picture with the encoder, as a
// 4K HDR-like 10-bit source scaled to 1080p, and says how fast it went.
func TestEncoder(ctx context.Context, name string) (string, error) {
	if name == "" {
		name = "cpu"
	}
	if Encoders[name] == "" {
		return "", fmt.Errorf("unknown encoder %q", name)
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	v := Video{Encoder: name, Height: 1080, BitrateK: 8000, KeyEvery: 6}
	args := append([]string{"-hide_banner", "-loglevel", "error"}, v.inputArgs()...)
	args = append(args, "-f", "lavfi", "-i", "testsrc2=size=3840x2160:rate=24:duration=2,format=yuv420p10le")
	args = append(args, v.args()...)
	args = append(args, "-f", "null", "-")
	start := time.Now()
	out, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s does not work here: %s", Encoders[name], encoderTrouble(name, string(out)))
	}
	speed := 2 / time.Since(start).Seconds()
	return fmt.Sprintf("%s works: 4K to 1080p at %.1fx real time (1x or more keeps up with one viewer)", Encoders[name], speed), nil
}

// encoderTrouble turns ffmpeg's error output into one line: the plain cause
// when it is a known one (ffmpeg's last line is a generic "maybe incorrect
// parameters"), else the first line that names the encoder, else the last.
func encoderTrouble(name, out string) string {
	low := strings.ToLower(out)
	switch {
	case strings.Contains(low, "libcuda.so") || strings.Contains(low, "libnvidia-encode") ||
		strings.Contains(low, "no nvidia devices") || strings.Contains(low, "cuda_error_no_device"):
		return "no NVIDIA graphics card is reachable inside the container. Give it the card (devices: nvidia.com/gpu=all, see the README) and test again"
	case strings.Contains(low, "openencodesessionex failed") || strings.Contains(low, "incompatible client key") ||
		strings.Contains(low, "driver does not support the required nvenc api version"):
		return "the NVIDIA card was found but refused to start an encoder (driver too old for this ffmpeg, or too many encodes at once): " + firstLine(out, "nvenc")
	case name == "vaapi" && strings.Contains(low, "permission denied"):
		return "the graphics device is there but the app may not open it. Run the container as root or add the render group (group_add: the group id of /dev/dri/renderD128) and test again"
	case name == "vaapi" && (strings.Contains(low, "input/output error") || strings.Contains(low, "va_getdriverbyname") ||
		strings.Contains(low, "vainitialize failed")):
		return "the graphics device is there but no driver for it loaded. Update to the latest image (it ships the Intel Quick Sync and AMD drivers); very new chips may need a newer driver than Debian has"
	case strings.Contains(low, "/dev/dri") || strings.Contains(low, "failed to initialise vaapi") ||
		strings.Contains(low, "no va display found"):
		return "no Intel/AMD graphics device is reachable inside the container. Pass /dev/dri to it (see the README) and test again"
	}
	for _, key := range []string{"nvenc", "vaapi", "libx264"} {
		if line := firstLine(out, key); line != "" {
			return line
		}
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// firstLine is the first line of out that contains key (any case), without
// ffmpeg's "[h264_nvenc @ 0x...]" prefix.
func firstLine(out, key string) string {
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(strings.ToLower(line), key) {
			continue
		}
		if i := strings.Index(line, "] "); strings.HasPrefix(line, "[") && i > 0 {
			line = line[i+2:]
		}
		return strings.TrimSpace(line)
	}
	return ""
}
