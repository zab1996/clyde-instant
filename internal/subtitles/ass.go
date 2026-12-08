package subtitles

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// assHeader is a plain white style with a black outline at the bottom.
const assHeader = `[Script Info]
ScriptType: v4.00+
PlayResX: 1280
PlayResY: 720
WrapStyle: 0
ScaledBorderAndShadow: yes

[V4+ Styles]
Format: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding
Style: Default,Arial,48,&H00FFFFFF,&H00FFFFFF,&H00000000,&H80000000,0,0,0,0,100,100,0,0,1,2.5,0,2,40,40,36,1

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
`

var (
	cueTime  = regexp.MustCompile(`^\s*(\d{1,2}):(\d{2}):(\d{2})[,.](\d{1,3})\s*-->\s*(\d{1,2}):(\d{2}):(\d{2})[,.](\d{1,3})`)
	htmlTag  = regexp.MustCompile(`(?i)</?[a-z][^<>]*>`)
	assStyle = strings.NewReplacer("<i>", `{\i1}`, "</i>", `{\i0}`, "<b>", `{\b1}`, "</b>", `{\b0}`, "<u>", `{\u1}`, "</u>", `{\u0}`,
		"<I>", `{\i1}`, "</I>", `{\i0}`, "<B>", `{\b1}`, "</B>", `{\b0}`, "<U>", `{\u1}`, "</U>", `{\u0}`)
)

// ToASS turns an SRT subtitle into an ASS script, which is what Plex Web
// draws. Italics, bold and underline are kept, other markup is dropped.
func ToASS(srt string) string {
	var b strings.Builder
	b.WriteString(assHeader)
	lines := strings.Split(strings.ReplaceAll(srt, "\r\n", "\n"), "\n")
	for i := 0; i < len(lines); i++ {
		m := cueTime.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		var text []string
		for i++; i < len(lines) && strings.TrimSpace(lines[i]) != ""; i++ {
			text = append(text, strings.TrimSpace(lines[i]))
		}
		t := strings.Join(text, `\N`)
		t = htmlTag.ReplaceAllString(assStyle.Replace(t), "")
		if t != "" {
			fmt.Fprintf(&b, "Dialogue: 0,%s,%s,Default,,0,0,0,,%s\n", assClock(m[1:5]), assClock(m[5:9]), t)
		}
	}
	return b.String()
}

// assClock writes h:mm:ss.cc from hours, minutes, seconds and milliseconds.
func assClock(p []string) string {
	h, _ := strconv.Atoi(p[0])
	ms, _ := strconv.Atoi((p[3] + "00")[:3])
	return fmt.Sprintf("%d:%s:%s.%02d", h, p[1], p[2], ms/10)
}
