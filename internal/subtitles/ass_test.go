package subtitles

import (
	"strings"
	"testing"
)

func TestToASS(t *testing.T) {
	got := ToASS("1\r\n00:00:01,050 --> 00:00:02,999\r\n<i>Hello</i> <font color=\"red\">there</font>\r\n- 3 < 4\r\n\r\n2\n01:02:03,4 --> 01:02:05,000\nBye, all\n\n3\n00:00:09,000 --> 00:00:10,000\n\n")
	_, events, _ := strings.Cut(got, "Effect, Text\n")
	want := `Dialogue: 0,0:00:01.05,0:00:02.99,Default,,0,0,0,,{\i1}Hello{\i0} there\N- 3 < 4
Dialogue: 0,1:02:03.40,1:02:05.00,Default,,0,0,0,,Bye, all
`
	if events != want {
		t.Errorf("got\n%s\nwant\n%s", events, want)
	}
	if !strings.HasPrefix(got, "[Script Info]") {
		t.Error("no ASS header")
	}
}
