package compat

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// Fit is what a player that does not direct play can take as it is: a
// bitrate and picture size it asked for (a quality setting, a remote limit)
// and the video it can decode. A release that fits is played untouched
// instead of being converted.
type Fit struct {
	MaxBitrateK int      // whole file, kbps; 0: any
	MaxHeight   int      // 0: any
	Codecs      []string // video codecs (ffprobe names); nil: any
	MaxBitDepth int      // 0: any
}

// Zero reports a Fit that asks for nothing.
func (f Fit) Zero() bool {
	return f.MaxBitrateK == 0 && f.MaxHeight == 0 && f.Codecs == nil && f.MaxBitDepth == 0
}

// OverBitrate reports a whole-file bitrate above a video bitrate limit:
// Plex apps limit the video, so the sound may add a quarter of the limit, at
// most 700 kbps.
func OverBitrate(totalK, maxVideoK float64) bool {
	return maxVideoK > 0 && totalK > maxVideoK+min(700, maxVideoK/4)
}

// Key names the Fit, to keep its picks apart (and in Activity).
func (f Fit) Key() string {
	var parts []string
	if f.MaxHeight > 0 {
		parts = append(parts, fmt.Sprintf("%dp", f.MaxHeight))
	}
	if f.MaxBitrateK > 0 {
		parts = append(parts, fmt.Sprintf("%.1f Mbps", float64(f.MaxBitrateK)/1000))
	}
	if f.Codecs != nil {
		parts = append(parts, strings.Join(f.Codecs, "/"))
	}
	if f.MaxBitDepth > 0 {
		parts = append(parts, fmt.Sprintf("%d-bit", f.MaxBitDepth))
	}
	return " (fits " + strings.Join(parts, " ") + ")"
}

var (
	hevcName  = regexp.MustCompile(`(?i)\b(x\.?265|h\.?265|hevc)\b`)
	av1Name   = regexp.MustCompile(`(?i)\bav1\b`)
	deepName  = regexp.MustCompile(`(?i)\b(10[ .-]?bit|hi10p?|hdr10|hdr|dv|dovi|dolby[ .]?vision)\b`)
	heightFor = map[string]int{"2160p": 2160, "4k": 2160, "1440p": 1440, "1080p": 1080, "1080i": 1080, "720p": 720,
		"576p": 576, "480p": 480, "sd": 480}
)

// Release says why a release does not fit, from its name, resolution and
// estimated bitrate (0: unknown); "" when it may. What the name does not
// say is checked once the file is opened (Media).
func (f Fit) Release(title, resolution string, bitrateK float64) string {
	if h := heightFor[strings.ToLower(resolution)]; f.MaxHeight > 0 && h > f.MaxHeight {
		return fmt.Sprintf("Larger than this player asked for (%s)", resolution)
	}
	if OverBitrate(bitrateK, float64(f.MaxBitrateK)) {
		return fmt.Sprintf("Bitrate above what this player asked for (%.1f Mbps)", bitrateK/1000)
	}
	if f.Codecs != nil {
		codec := "h264"
		switch {
		case hevcName.MatchString(title):
			codec = "hevc"
		case av1Name.MatchString(title):
			codec = "av1"
		}
		if !slices.Contains(f.Codecs, codec) {
			return "This player cannot play " + codec
		}
	}
	if f.MaxBitDepth > 0 && f.MaxBitDepth < 10 && deepName.MatchString(title) {
		return "This player cannot play 10-bit/HDR"
	}
	return ""
}

// Media says why an opened file does not fit; "" when it does.
func (f Fit) Media(mi *catalog.MediaInfo) string {
	if mi == nil || mi.Placeholder {
		return ""
	}
	v := mi.Video()
	if v == nil {
		return "no video"
	}
	switch {
	case f.MaxHeight > 0 && v.Height > f.MaxHeight+8:
		return fmt.Sprintf("%dp, more than this player asked for", v.Height)
	case OverBitrate(float64(mi.BitrateK), float64(f.MaxBitrateK)):
		return fmt.Sprintf("%.1f Mbps, more than this player asked for", float64(mi.BitrateK)/1000)
	case f.Codecs != nil && !slices.Contains(f.Codecs, v.Codec):
		return "this player cannot play " + v.Codec
	case f.MaxBitDepth > 0 && v.BitDepth > f.MaxBitDepth:
		return fmt.Sprintf("this player cannot play %d-bit", v.BitDepth)
	}
	return ""
}
