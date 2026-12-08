// Package compat decides which releases a Plex client can play as they are,
// so that with direct play only a browser is given a release it can play
// rather than one that would need converting.
package compat

import (
	"path"
	"regexp"
	"strings"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// Class is the kind of client: native Plex apps play almost any file;
// browsers (Plex Web) only a narrow set.
type Class string

const (
	Native  Class = ""
	Browser Class = "browser"
)

var browserPlatforms = map[string]bool{"chrome": true, "firefox": true, "safari": true, "edge": true,
	"opera": true, "microsoft edge": true, "chromium": true}

// ClassOf tells a browser from a native app by the X-Plex-Product and
// X-Plex-Platform the client sends. Plex's desktop apps (Plex for Windows,
// Plex HTPC) are native even though they are built on web code.
func ClassOf(product, platform string) Class {
	if strings.EqualFold(strings.TrimSpace(product), "Plex Web") || browserPlatforms[strings.ToLower(strings.TrimSpace(platform))] {
		return Browser
	}
	return Native
}

var (
	badVideo = regexp.MustCompile(`(?i)\b(x\.?265|h\.?265|hevc|av1|10[ .-]?bit|hi10p?|dv|dovi|dolby[ .]?vision)\b`)
	badAudio = regexp.MustCompile(`(?i)(\bddp|\bdd\+|\be-?ac-?3\b|\bac-?3\b|\bdd[ .+]?[257][ .]?[01]\b|\btruehd\b|\batmos\b|\bdts\b|\bdts-?(hd|x|ma)\b|\bflac\b|\blpcm\b|\bpcm\b)`)
	goodTags = regexp.MustCompile(`(?i)\b(yts|yify)\b`)
	aacTag   = regexp.MustCompile(`(?i)\baac`)
	mp4Tag   = regexp.MustCompile(`(?i)\.mp4\b|\bmp4\b`)
)

// NameAllows judges a release by its name before anything is fetched: it
// rejects what a browser cannot decode (HEVC, AV1, 10-bit, Dolby Vision;
// Dolby/DTS/lossless audio) and gives a bonus to names that are usually
// AAC or MP4 (YTS/YIFY, AAC, .mp4), so those are tried first.
func NameAllows(c Class, title, file string) (ok bool, why string, bonus float64) {
	if c != Browser {
		return true, "", 0
	}
	// Any container plays (a browser gets it repackaged into MP4 if need
	// be, never re-encoded), but a real .mp4 needs nothing at all: first.
	for _, n := range []string{file, title} {
		switch strings.ToLower(path.Ext(strings.TrimSpace(n))) {
		case ".mp4", ".m4v", ".mov":
			bonus += 80
		}
	}
	if m := badVideo.FindString(title); m != "" {
		return false, "Browser cannot play the video (" + m + ")", 0
	}
	if m := badAudio.FindString(title); m != "" {
		return false, "Browser cannot play the audio (" + strings.TrimSpace(m) + ")", 0
	}
	if goodTags.MatchString(title) {
		bonus += 60
	}
	if aacTag.MatchString(title) {
		bonus += 25
	}
	if mp4Tag.MatchString(title) {
		bonus += 25
	}
	return true, "", bonus
}

var browserAudio = map[string]bool{"aac": true, "mp3": true, "opus": true}

// DirectPlayable is Playable in a container the browser opens itself.
func DirectPlayable(c Class, mi *catalog.MediaInfo) bool {
	ok, _ := Playable(c, mi)
	return ok && (c != Browser || mi == nil || map[string]bool{"mp4": true, "m4v": true, "mov": true}[strings.ToLower(mi.Container)])
}

// Playable checks a probed file: whether the class can play its video and
// audio as they are. For a browser the container does not matter: MP4
// plays directly, anything else is repackaged into MP4 (streams copied).
func Playable(c Class, mi *catalog.MediaInfo) (bool, string) {
	if c != Browser || mi == nil || mi.Placeholder {
		return true, ""
	}
	if v := mi.Video(); v != nil && (v.Codec != "h264" || v.BitDepth > 8) {
		return false, "video " + v.Codec
	}
	if a := mi.Audio(); a != nil && !browserAudio[strings.ToLower(a.Codec)] {
		return false, "audio " + a.Codec
	}
	return true, ""
}

// ImageSubtitle reports a bitmap subtitle codec (PGS, VobSub, DVB): most
// clients cannot draw these themselves and Plex converts the video to burn
// them in.
func ImageSubtitle(codec string) bool {
	switch strings.ToLower(codec) {
	case "hdmv_pgs_subtitle", "pgs", "pgssub", "dvd_subtitle", "vobsub", "dvb_subtitle", "dvbsub", "xsub":
		return true
	}
	return false
}
