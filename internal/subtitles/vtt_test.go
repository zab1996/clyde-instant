package subtitles

import (
	"strings"
	"testing"
)

func TestToVTT(t *testing.T) {
	srt := "\ufeff1\r\n00:00:01,5 --> 00:00:02,250\r\n<i>Hello</i> <font color=\"red\">you</font> & me\r\n\r\n2\r\n1:02:03,000 --> 1:02:04,000\r\na < b\r\nline two\r\n"
	want := "WEBVTT\n\n00:00:01.500 --> 00:00:02.250\n<i>Hello</i> you &amp; me\n\n01:02:03.000 --> 01:02:04.000\na &lt; b\nline two\n\n"
	if got := ToVTT(srt); got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
}

func TestVTTSegment(t *testing.T) {
	srt := "1\n00:00:01,000 --> 00:00:02,000\nOne\n\n2\n00:00:05,500 --> 00:00:07,000\nTwo\n\n3\n00:01:00,000 --> 00:01:01,000\nThree\n"
	got := VTTSegment(srt, 4, 10)
	want := "WEBVTT\nX-TIMESTAMP-MAP=MPEGTS:0,LOCAL:00:00:00.000\n\n00:00:05.500 --> 00:00:07.000\nTwo\n\n"
	if got != want {
		t.Errorf("got %q", got)
	}
	// Two runs of a stream wrote the same cue: once.
	if s := VTTSegment(srt+"\n\n1\n00:00:05,500 --> 00:00:07,000\nTwo\n", 4, 10); strings.Count(s, "Two") != 1 {
		t.Errorf("got %q", s)
	}
	// A cue running across the cut is in both segments.
	if s := VTTSegment(srt, 0, 6); !strings.Contains(s, "One") || !strings.Contains(s, "Two") {
		t.Errorf("got %q", s)
	}
}
