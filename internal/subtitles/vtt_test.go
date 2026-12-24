package subtitles

import "testing"

func TestToVTT(t *testing.T) {
	srt := "\ufeff1\r\n00:00:01,5 --> 00:00:02,250\r\n<i>Hello</i> <font color=\"red\">you</font> & me\r\n\r\n2\r\n1:02:03,000 --> 1:02:04,000\r\na < b\r\nline two\r\n"
	want := "WEBVTT\n\n00:00:01.500 --> 00:00:02.250\n<i>Hello</i> you &amp; me\n\n01:02:03.000 --> 01:02:04.000\na &lt; b\nline two\n\n"
	if got := ToVTT(srt); got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
}
