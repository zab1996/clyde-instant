package stream

import (
	"context"
	"crypto/sha1"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Output is how a session writes its one video and one sound track.
type Output struct {
	Audio Audio
	Video Video
	// CopySub is one of the file's own subtitles, text or picture (its stream index)
	// copied into a Matroska stream, for an app that shows it from there
	// (Plex for Roku). 0 copies none: index 0 is never a subtitle.
	CopySub int
	// CopySubToSRT converts CopySub to SRT instead of copying it: MP4's
	// mov_text cannot go into Matroska as it is.
	CopySubToSRT bool
	// TeeSub is one of the file's own text subtitles (its stream index)
	// an HLS session also writes out as SRT while it makes the segments, on
	// the same clock, for players that take the subtitle as a rendition in
	// the stream (HLS.Cues). 0 writes none.
	TeeSub int
}

// Video says how the picture is written: copied (the zero value) or
// converted to H.264 for a client that cannot play it or asked for less.
type Video struct {
	Encoder  string // "" copies; else Encoders' names: "cpu", "nvidia", "vaapi"
	Height   int    // scaled down to this height; 0 keeps it
	BitrateK int    // target bitrate
	Tonemap  bool   // HDR source: convert to SDR colours
	// HWDecode decodes and scales on the graphics card too (nvidia and
	// vaapi), not only encodes there. Set for the codecs cards decode
	// (HWDecodes); a run that fails with it is retried without.
	HWDecode bool
	// KeyEvery is the segment length: a keyframe is forced at every multiple
	// of it (source time), so segments can be cut there.
	KeyEvery float64
	// Burn draws a subtitle into the picture; nil draws none.
	Burn *Burn
}

// Burn is a subtitle drawn into the converted picture, for apps that cannot
// show it themselves (Plex for Roku asks with subtitles=burn): a subtitle
// file (File, SRT, see SubtitleFile) or one of the file's own picture
// subtitles (Stream, its index: PGS, VobSub). Drawing happens on the
// processor, so the card only encodes.
type Burn struct {
	File   string
	Stream int // used when File is ""
	// Shift is how far the output's clock runs behind the file's: a stream
	// started at an offset without -copyts begins at 0, the subtitle file at
	// the film's start.
	Shift float64
}

// SubtitleFile saves an SRT subtitle where ffmpeg's subtitles filter can
// read it: a name with nothing the filter would need escaped.
func SubtitleFile(srt []byte) (string, error) {
	dir := filepath.Join(os.TempDir(), "clyde-instant-burn")
	if strings.ContainsFunc(dir, func(r rune) bool { return !strings.ContainsRune(safePathChars, r) }) {
		dir = "/tmp/clyde-instant-burn"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, fmt.Sprintf("%x.srt", sha1.Sum(srt)))
	if _, err := os.Stat(p); err == nil {
		return p, nil
	}
	tmp, err := os.CreateTemp(dir, "part-")
	if err != nil {
		return "", err
	}
	if _, err := tmp.Write(srt); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return "", err
	}
	tmp.Close()
	return p, os.Rename(tmp.Name(), p)
}

const safePathChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-"

// burnsImage reports a picture subtitle drawn in from the input.
func (v Video) burnsImage() bool { return v.Converts() && v.Burn != nil && v.Burn.File == "" }

// Encoders are the video encoders a server can use, by setting name.
var Encoders = map[string]string{
	"cpu":    "libx264",
	"nvidia": "h264_nvenc",
	"vaapi":  "h264_vaapi",
}

// VAAPIDevice is the render device VAAPI encodes on.
const VAAPIDevice = "/dev/dri/renderD128"

// describe says in a few words how the picture is written, for the log.
func (v Video) describe() string {
	if !v.Converts() {
		return "copied"
	}
	d := fmt.Sprintf("%s to H.264", Encoders[v.Encoder])
	if v.Height > 0 {
		d += fmt.Sprintf(" %dp", v.Height)
	}
	if v.BitrateK > 0 {
		d += fmt.Sprintf(" %d kbps", v.BitrateK)
	}
	if v.Tonemap {
		d += ", HDR to SDR"
	}
	if v.Burn != nil {
		d += ", subtitles drawn in"
	}
	if v.hwDecode() {
		d += ", decoded on the card"
	} else if v.Encoder != "cpu" {
		d += ", decoded on the processor"
	}
	return d
}

// Converts reports a video conversion.
func (v Video) Converts() bool { return v.Encoder != "" }

// HWDecodes reports whether graphics cards decode codec (ffprobe's name):
// H.264 and HEVC, 8 and 10 bit, on every card the encoders support. Others
// (AV1, VC-1, MPEG-2...) are decoded by the processor.
func HWDecodes(codec string) bool { return codec == "h264" || codec == "hevc" }

// hwDecode reports whether this conversion decodes on the card.
func (v Video) hwDecode() bool {
	return v.HWDecode && v.Burn == nil && (v.Encoder == "nvidia" || v.Encoder == "vaapi")
}

// inputArgs come before -i.
func (v Video) inputArgs() []string {
	switch {
	case v.hwDecode() && v.Encoder == "vaapi":
		// One named device for the decoder and the filters (hwupload).
		return []string{"-init_hw_device", "vaapi=va:" + VAAPIDevice, "-filter_hw_device", "va",
			"-hwaccel", "vaapi", "-hwaccel_device", "va", "-hwaccel_output_format", "vaapi"}
	case v.hwDecode() && v.Tonemap:
		// HDR is turned to SDR with OpenCL on the same card.
		return []string{"-init_hw_device", "cuda=cu", "-init_hw_device", "opencl=ocl", "-filter_hw_device", "ocl",
			"-hwaccel", "cuda", "-hwaccel_device", "cu", "-hwaccel_output_format", "cuda"}
	case v.hwDecode():
		return []string{"-hwaccel", "cuda", "-hwaccel_output_format", "cuda"}
	case v.Encoder == "vaapi":
		return []string{"-vaapi_device", VAAPIDevice}
	}
	return nil
}

// tonemap converts HDR to SDR colours on the processor.
var tonemap = []string{"zscale=t=linear:npl=100", "format=gbrpf32le", "zscale=p=bt709",
	"tonemap=tonemap=hable:desat=0", "zscale=t=bt709:m=bt709:r=tv"}

// filter is the -vf chain: scale, HDR to SDR, and the pixel format the
// encoder takes.
func (v Video) filter() string {
	if v.hwDecode() {
		return v.hwFilter()
	}
	var f []string
	if v.burnsImage() {
		// The subtitle's pictures go on at the file's own size, before
		// scaling (filtergraph in Output.args).
		f = append(f, "overlay=eof_action=pass")
	}
	if v.Height > 0 {
		f = append(f, "scale=-2:"+strconv.Itoa(v.Height))
	}
	if v.Tonemap {
		f = append(f, tonemap...)
	}
	if b := v.Burn; b != nil && b.File != "" {
		// Text is drawn after scaling and tone mapping: sized for the
		// output, in SDR colours.
		sub := "subtitles=filename=" + b.File
		if b.Shift > 0 {
			sh := strconv.FormatFloat(b.Shift, 'f', 3, 64)
			sub = "setpts=PTS+" + sh + "/TB," + sub + ",setpts=PTS-" + sh + "/TB"
		}
		f = append(f, sub)
	}
	if v.Encoder == "vaapi" {
		return strings.Join(append(f, "format=nv12", "hwupload"), ",")
	}
	return strings.Join(append(f, "format=yuv420p"), ",")
}

// hwFilter keeps the picture on the card it was decoded on: scaled there,
// and HDR turned to SDR there (VAAPI's own tone mapper; OpenCL on NVIDIA),
// after scaling, which is a quarter of the work at 4K.
func (v Video) hwFilter() string {
	size := ""
	if v.Height > 0 {
		size = "w=-2:h=" + strconv.Itoa(v.Height) + ":"
	}
	switch {
	case v.Encoder == "vaapi" && v.Tonemap:
		// Scaled first, still 10-bit, so the tone mapper works on the output
		// size (Ether's order). tonemap_vaapi needs the file's HDR10
		// mastering data; without it the run fails and the session redoes
		// it on the processor.
		return "scale_vaapi=" + size + "format=p010le,tonemap_vaapi=format=nv12:t=bt709:m=bt709:p=bt709"
	case v.Encoder == "vaapi":
		return "scale_vaapi=" + size + "format=nv12"
	case v.Tonemap:
		return "scale_cuda=" + size + "format=p010le,hwdownload,format=p010le,hwupload," +
			"tonemap_opencl=tonemap=hable:desat=0:format=nv12:t=bt709:m=bt709:p=bt709,hwdownload,format=nv12"
	}
	return "scale_cuda=" + size + "format=yuv420p"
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
	if o.Video.burnsImage() {
		// Picture subtitles join the video in a filtergraph: [0:v:0] and the
		// subtitle track in, the chain of filter() out.
		va := o.Video.args()
		for i := 0; i+1 < len(va); i++ {
			if va[i] == "-vf" {
				graph := "[0:v:0][0:" + strconv.Itoa(o.Video.Burn.Stream) + "]" + va[i+1] + "[v]"
				va = append(append([]string{"-filter_complex", graph}, va[:i]...), va[i+2:]...)
				break
			}
		}
		out := append([]string{"-map", "[v]", "-map", track}, va...)
		return append(out, o.Audio.codecArgs()...)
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

// TestEncoder converts a 4K HDR HEVC 10-bit clip (the hard case: a 4K
// film for a 1080p screen) to 1080p SDR H.264 the way a session would, and
// says how fast it went.
func TestEncoder(ctx context.Context, name string) (string, error) {
	if name == "" {
		name = "cpu"
	}
	if Encoders[name] == "" {
		return "", fmt.Errorf("unknown encoder %q", name)
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "encoder-test-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	clip := filepath.Join(dir, "hdr.mkv")
	const seconds = 4
	src := "testsrc2=size=3840x2160:rate=24:duration=" + strconv.Itoa(seconds) +
		",format=yuv420p10le,setparams=color_trc=smpte2084:color_primaries=bt2020:colorspace=bt2020nc"
	if out, err := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", src,
		// Real HDR10 carries mastering data, and VAAPI's tone mapper refuses
		// frames without it ("No mastering display data from input").
		"-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "log-level=none:hdr10=1:repeat-headers=1:"+
			"master-display=G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50):max-cll=1000,400",
		"-color_trc", "smpte2084", "-color_primaries", "bt2020", "-colorspace", "bt2020nc", clip).CombinedOutput(); err != nil {
		return "", fmt.Errorf("could not make the test clip: %s", firstLine(string(out), "")+err.Error())
	}
	try := func(v Video) (time.Duration, string, error) {
		args := append([]string{"-hide_banner", "-loglevel", "error"}, v.inputArgs()...)
		args = append(args, "-i", clip)
		args = append(args, v.args()...)
		// One untimed frame first: the card's first use compiles its filters
		// (kept afterwards), which says nothing about playback speed.
		_ = exec.CommandContext(ctx, "ffmpeg", append(append([]string{}, args...), "-frames:v", "1", "-f", "null", "-")...).Run()
		args = append(args, "-f", "null", "-")
		start := time.Now()
		out, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput()
		return time.Since(start), string(out), err
	}
	v := Video{Encoder: name, Height: 1080, BitrateK: 8000, KeyEvery: 6, Tonemap: true, HWDecode: true}
	took, out, err := try(v)
	how := "decoded, scaled and colour-converted on the card"
	if name == "cpu" {
		how = "all on the processor"
	} else if err != nil {
		// What a session does next: decode on the processor.
		cardSaid := encoderTrouble(name, out)
		v.HWDecode = false
		if took, out, err = try(v); err == nil {
			how = "the card only encodes: it could not decode or colour-convert this HDR clip, so those ran on the processor (the card said: " + cardSaid + ")"
		}
	}
	if err != nil {
		why := encoderTrouble(name, out)
		if name == "vaapi" {
			if va := vaReport(ctx); va != "" {
				why += ". vainfo says: " + va
			}
		}
		return "", fmt.Errorf("%s does not work here: %s", Encoders[name], why)
	}
	speed := seconds / took.Seconds()
	return fmt.Sprintf("%s works: 4K HDR to 1080p at %.1fx real time, %s (1x or more keeps up with one viewer)", Encoders[name], speed, how), nil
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
		return "the graphics device is there but no driver for it loaded. Update to the latest image (it ships the Intel Quick Sync and AMD drivers, Intel 25.2 for chips up to Arrow Lake and Arc B-series)"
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

// vaReport is what libva says when it opens the graphics device: which
// driver it tried and whether that loaded. ffmpeg only says the device
// failed; this names the driver, for a report.
func vaReport(ctx context.Context) string {
	out, _ := exec.CommandContext(ctx, "vainfo", "--display", "drm", "--device", VAAPIDevice).CombinedOutput()
	return vaLines(string(out))
}

func vaLines(out string) string {
	var keep []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		low := strings.ToLower(line)
		if strings.Contains(low, "trying to open") || strings.Contains(low, "va_opendriver") ||
			strings.Contains(low, "libva error") || strings.Contains(low, "driver version") ||
			strings.Contains(low, "failed") {
			keep = append(keep, strings.TrimPrefix(strings.TrimPrefix(line, "libva info: "), "vainfo: "))
		}
	}
	if len(keep) > 6 {
		keep = keep[:6]
	}
	return strings.Join(keep, "; ")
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

// TeeableSubtitle reports a text subtitle codec ffmpeg turns into SRT. Only
// these are written out beside HLS segments: a track it cannot convert
// would fail the whole run, picture and all.
func TeeableSubtitle(codec string) bool {
	switch strings.ToLower(codec) {
	case "subrip", "srt", "ass", "ssa", "webvtt", "mov_text", "text":
		return true
	}
	return false
}
