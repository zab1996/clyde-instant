package subtitles

import (
	"fmt"
	"strconv"
	"strings"
)

// ToVTT turns an SRT subtitle into WebVTT, which Plex for Roku asks for
// (/library/streams/{id}?format=webvtt): the Roku player shows nothing when
// given SRT there. Italics, bold and underline are kept, other markup is
// dropped.
func ToVTT(srt string) string {
	var b strings.Builder
	b.WriteString("WEBVTT\n\n")
	lines := strings.Split(strings.ReplaceAll(strings.TrimPrefix(srt, "\ufeff"), "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		m := cueTime.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		var text []string
		for i++; i < len(lines) && strings.TrimSpace(lines[i]) != ""; i++ {
			text = append(text, vttText(strings.TrimSpace(lines[i])))
		}
		if t := strings.Join(text, "\n"); strings.TrimSpace(t) != "" {
			fmt.Fprintf(&b, "%s --> %s\n%s\n\n", vttClock(m[1:5]), vttClock(m[5:9]), t)
		}
	}
	return b.String()
}

// vttText keeps <i>, <b> and <u> and escapes the rest, as WebVTT cue text
// treats < and & as markup.
func vttText(s string) string {
	s = htmlTag.ReplaceAllStringFunc(s, func(tag string) string {
		switch strings.ToLower(tag) {
		case "<i>", "</i>", "<b>", "</b>", "<u>", "</u>":
			return strings.ToLower(tag)
		}
		return ""
	})
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "-->", "->")
	for _, t := range []string{"i", "b", "u"} {
		s = strings.ReplaceAll(s, "<"+t+">", "\x00"+t+"\x01")
		s = strings.ReplaceAll(s, "</"+t+">", "\x00/"+t+"\x01")
	}
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return strings.NewReplacer("\x00", "<", "\x01", ">").Replace(s)
}

// vttClock writes hh:mm:ss.mmm from hours, minutes, seconds and milliseconds.
func vttClock(p []string) string {
	h, _ := strconv.Atoi(p[0])
	ms, _ := strconv.Atoi((p[3] + "00")[:3])
	return fmt.Sprintf("%02d:%s:%s.%03d", h, p[1], p[2], ms)
}

// VTTSegment is the cues of an SRT subtitle shown between from and to
// (seconds on the title's clock) as one WebVTT segment of an HLS subtitle
// rendition. HLS players place WebVTT on the video's MPEG-TS clock through
// X-TIMESTAMP-MAP; the TS segments keep the title's clock with no offset
// (-copyts, -muxdelay 0), so cue time t is MPEG-TS time t.
func VTTSegment(srt string, from, to float64) string {
	var b strings.Builder
	b.WriteString("WEBVTT\nX-TIMESTAMP-MAP=MPEGTS:0,LOCAL:00:00:00.000\n\n")
	lines := strings.Split(strings.ReplaceAll(strings.TrimPrefix(srt, "\ufeff"), "\r\n", "\n"), "\n")
	seen := map[string]bool{} // cues written out by two runs of a stream
	for i := 0; i < len(lines); i++ {
		m := cueTime.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		start, end := seconds(m[1:5]), seconds(m[5:9])
		var text []string
		for i++; i < len(lines) && strings.TrimSpace(lines[i]) != ""; i++ {
			text = append(text, vttText(strings.TrimSpace(lines[i])))
		}
		t := strings.Join(text, "\n")
		key := fmt.Sprintf("%.3f|%.3f|%s", start, end, t)
		if strings.TrimSpace(t) == "" || end <= from || start >= to || seen[key] {
			continue
		}
		seen[key] = true
		fmt.Fprintf(&b, "%s --> %s\n%s\n\n", vttClock(m[1:5]), vttClock(m[5:9]), t)
	}
	return b.String()
}

func seconds(p []string) float64 {
	h, _ := strconv.Atoi(p[0])
	mi, _ := strconv.Atoi(p[1])
	s, _ := strconv.Atoi(p[2])
	ms, _ := strconv.Atoi((p[3] + "00")[:3])
	return float64(h*3600+mi*60+s) + float64(ms)/1000
}
