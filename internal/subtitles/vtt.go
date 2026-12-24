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
