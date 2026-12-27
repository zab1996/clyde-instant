package pms

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
	"github.com/zab1996/clyde-instant/internal/stream"
)

// Conversions as Plex Media Server does them, when Direct play only is off:
// a Plex app that cannot play the video, or asked for a lower quality (a
// remote quality limit, or 720p picked in the player), gets it converted to
// H.264; sound the app cannot play becomes AAC. Direct play only still
// refuses all of it.

// maxConvertHeight is the largest picture a conversion makes: 4K H.264 is
// more than most machines encode in real time, and any client that cannot
// play the 4K original takes 1080p.
const maxConvertHeight = 1080

// clientProfile is what an app says about the streams it takes when it does
// not direct play (X-Plex-Client-Profile-Extra).
type clientProfile struct {
	videoCodecs, audioCodecs []string // for this protocol; nil when not said
	limits                   []limitation
}

// limitation is an add-limitation upper bound, e.g. hevc video.bitDepth 8.
type limitation struct {
	codec, name string // codec "*" for any
	upper       int
}

// parseProfileExtra reads "directive(k=v&k=v)+directive(...)". Only the
// transcode targets of protocol (hls, dash) and upper bounds are used.
func parseProfileExtra(extra, protocol string) clientProfile {
	var p clientProfile
	for _, d := range strings.Split(extra, "+") {
		name, args, ok := strings.Cut(strings.TrimSpace(d), "(")
		if !ok {
			continue
		}
		q, err := url.ParseQuery(strings.TrimSuffix(args, ")"))
		if err != nil {
			continue
		}
		switch name {
		case "append-transcode-target-codec", "add-transcode-target":
			if q.Get("type") != "videoProfile" || (q.Get("protocol") != "" && q.Get("protocol") != protocol) {
				continue
			}
			if v := q.Get("videoCodec"); v != "" {
				p.videoCodecs = append(p.videoCodecs, codecList(v)...)
			}
			if v := q.Get("audioCodec"); v != "" {
				p.audioCodecs = append(p.audioCodecs, codecList(v)...)
			}
		case "add-limitation":
			if q.Get("scope") != "videoCodec" || q.Get("type") != "upperBound" {
				continue
			}
			// A limit on what a conversion writes (for one protocol or the
			// transcode context) says nothing about playing the file.
			if pr := q.Get("protocol"); (pr != "" && pr != "*" && pr != "http") || q.Get("context") == "transcode" {
				continue
			}
			n, err := strconv.Atoi(q.Get("value"))
			if err != nil {
				continue
			}
			p.limits = append(p.limits, limitation{codec: normCodec(q.Get("scopeName")), name: q.Get("name"), upper: n})
		}
	}
	return p
}

func codecList(v string) []string {
	var out []string
	for _, c := range strings.Split(v, ",") {
		if c = normCodec(c); c != "" {
			out = append(out, c)
		}
	}
	return out
}

// normCodec maps Plex's codec names to ffprobe's.
func normCodec(c string) string {
	c = strings.ToLower(strings.TrimSpace(c))
	switch c {
	case "dca", "dts-hd", "dtshd":
		return "dts"
	case "h265", "x265":
		return "hevc"
	case "mpeg2":
		return "mpeg2video"
	}
	return c
}

// playPlan is how a client that does not direct play gets the title.
type playPlan struct {
	out   stream.Output
	video catalog.Stream // the video as the client gets it
	audio *catalog.Stream
	why   string // why the video is converted; "" when it is copied
	// fit is what the client can take as it is; swap says another release
	// may avoid the conversion (it is about size, bitrate or codec).
	fit  compat.Fit
	swap bool
	// burnOnly: the only reason to convert is drawing a subtitle in
	// (out.Video.Burn); another release that also needs only that will do.
	burnOnly bool
}

// plan decides, from what the client asked for, what is copied and what is
// converted. With Direct play only on, a browser's plan is a copy (its sound
// aside); an app's says what would need converting, which is then refused
// (planRefused), and quality choices are not followed.
func (s *Server) plan(r *http.Request, m *catalog.Movie) playPlan {
	audio, as := s.sound(r.Context(), m)
	p := playPlan{out: stream.Output{Audio: audio}, audio: as}
	vs := m.Info().Video()
	if vs == nil {
		return p
	}
	p.video = *vs
	dpo := s.directPlayOnly()
	if dpo && ClientClass(r.Context()) == compat.Browser {
		return p
	}
	q := r.URL.Query()
	protocol := q.Get("protocol")
	if protocol == "" {
		protocol = "dash"
	}
	prof := parseProfileExtra(plexParam(r, "X-Plex-Client-Profile-Extra"), protocol)
	browser := ClientClass(r.Context()) == compat.Browser

	// Sound.
	if as != nil && !audio.Convert {
		wrong := q.Get("directStreamAudio") == "0" ||
			(prof.audioCodecs != nil && !slices.Contains(prof.audioCodecs, normCodec(as.Codec))) ||
			(browser && !compat.BrowserAudio(as.Codec))
		if wrong {
			p.out.Audio.Convert = true
			out := *as
			out.Codec, out.Profile, out.SampleRate = "aac", "", 48000
			out.Channels = min(max(as.Channels, 1), stream.MaxChannels)
			p.audio = &out
		}
	}

	// Picture.
	// A resolution counts only with a bitrate: it is a quality the viewer
	// picked, not the size of their screen.
	maxK, _ := strconv.Atoi(q.Get("maxVideoBitrate"))
	reqW, reqH := 0, 0
	if maxK > 0 {
		reqW, reqH = parseResolution(q.Get("videoResolution"))
	}
	srcK := m.Info().BitrateK
	p.fit = clientFit(browser, prof, maxK, reqH)
	p.swap = true
	switch {
	case browser && (vs.Codec != "h264" || vs.BitDepth > 8):
		p.why = fmt.Sprintf("the browser cannot play %s %d-bit", vs.Codec, vs.BitDepth)
	case prof.videoCodecs != nil && !slices.Contains(prof.videoCodecs, normCodec(vs.Codec)):
		p.why = "the app cannot play " + vs.Codec
	case limited(prof.limits, vs) != "":
		p.why = limited(prof.limits, vs)
	case dpo:
		// Direct play only: a quality the viewer picked does not convert;
		// they get the original, as from a server that cannot convert.
	case reqH > 0 && (vs.Height > reqH+8 || vs.Width > reqW+8):
		p.why = fmt.Sprintf("the app asked for %dx%d", reqW, reqH)
	case compat.OverBitrate(float64(srcK), float64(maxK)):
		p.why = fmt.Sprintf("the app asked for at most %d kbps", maxK)
	case q.Get("directStream") == "0" && maxK == 0:
		// Without a quality limit this is the app's own wish (to burn in
		// subtitles, say): no other release helps. With one, a file within
		// it is copied, as Ether does.
		p.why, p.swap = "the app asked for a conversion", false
	}
	burn := s.burnFor(r, m)
	if burn != nil && (p.why == "" || !p.swap) {
		p.why, p.burnOnly, p.swap = "the app asked for subtitles drawn into the picture", true, false
		if vs.Height > maxConvertHeight+8 {
			// The conversion is 1080p anyway: a 1080p release converts in
			// a quarter of the time a 4K one takes (4K with subtitles
			// stuttered, then stopped, on Plex for Roku).
			p.swap = true
			p.fit = compat.Fit{MaxHeight: maxConvertHeight}
		}
	}
	if p.why == "" {
		return p
	}

	h := vs.Height
	if reqH > 0 && vs.Width > 0 {
		h = min(h, reqH, vs.Height*reqW/vs.Width)
	}
	h = min(h, maxConvertHeight) &^ 1
	k := defaultBitrate(h)
	if maxK > 0 {
		k = min(k, maxK)
	}
	if srcK > 0 {
		k = min(k, srcK)
	}
	v := stream.Video{Encoder: s.videoEncoder(), BitrateK: k,
		Tonemap:  vs.ColorTrc == "smpte2084" || vs.ColorTrc == "arib-std-b67",
		HWDecode: stream.HWDecodes(vs.Codec), Burn: burn}
	if h < vs.Height {
		v.Height = h
	}
	p.out.Video = v
	w := vs.Width
	if vs.Height > 0 && h != vs.Height {
		w = (vs.Width*h/vs.Height + 1) &^ 1
	}
	p.video = catalog.Stream{Index: vs.Index, Type: 1, Codec: "h264", Profile: "high", Width: w, Height: h,
		FrameRate: vs.FrameRate, BitDepth: 8, Level: 40, Language: vs.Language}
	return p
}

// clientFit is what the client takes as it is, for finding a release that
// needs no conversion.
func clientFit(browser bool, prof clientProfile, maxK, reqH int) compat.Fit {
	f := compat.Fit{MaxBitrateK: maxK, MaxHeight: reqH}
	if browser {
		f.Codecs, f.MaxBitDepth = []string{"h264"}, 8
	} else if prof.videoCodecs != nil {
		f.Codecs = slices.Clone(prof.videoCodecs)
	}
	for _, l := range prof.limits {
		switch l.name {
		case "video.bitDepth":
			if l.codec == "*" || f.Codecs == nil || (len(f.Codecs) == 1 && f.Codecs[0] == l.codec) {
				f.MaxBitDepth = minPositive(f.MaxBitDepth, l.upper)
			}
		case "video.height":
			if l.codec == "*" {
				f.MaxHeight = minPositive(f.MaxHeight, l.upper)
			}
		}
	}
	return f
}

func minPositive(a, b int) int {
	if a == 0 {
		return b
	}
	return min(a, b)
}

// limited names an upper bound of the app's that the video exceeds.
func limited(limits []limitation, vs *catalog.Stream) string {
	for _, l := range limits {
		if l.codec != "*" && l.codec != normCodec(vs.Codec) {
			continue
		}
		var v int
		switch l.name {
		case "video.bitDepth":
			v = vs.BitDepth
		case "video.height":
			v = vs.Height
		case "video.width":
			v = vs.Width
		case "video.level":
			v = vs.Level
		default:
			continue
		}
		if v > l.upper {
			return fmt.Sprintf("the app takes %s %s up to %d", vs.Codec, strings.TrimPrefix(l.name, "video."), l.upper)
		}
	}
	return ""
}

func parseResolution(s string) (w, h int) {
	a, b, ok := strings.Cut(s, "x")
	if !ok {
		return 0, 0
	}
	w, _ = strconv.Atoi(a)
	h, _ = strconv.Atoi(b)
	if w <= 0 || h <= 0 {
		return 0, 0
	}
	return w, h
}

// defaultBitrate is the bitrate a conversion to this height aims for (kbps).
func defaultBitrate(h int) int {
	switch {
	case h <= 480:
		return 2000
	case h <= 720:
		return 4000
	default:
		return 8000
	}
}

func (s *Server) videoEncoder() string {
	if s.VideoEncoder == nil {
		return "cpu"
	}
	if e := s.VideoEncoder(); stream.Encoders[e] != "" {
		return e
	}
	return "cpu"
}

// videoOut describes a conversion for the Status page.
func videoOut(p playPlan) string {
	if p.why == "" {
		return ""
	}
	return fmt.Sprintf("H.264 %dp %.1f Mbps", p.video.Height, float64(p.out.Video.BitrateK)/1000)
}
