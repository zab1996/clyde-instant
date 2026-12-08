package compat

import (
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

func TestFit(t *testing.T) {
	f := Fit{MaxBitrateK: 4000, MaxHeight: 720, Codecs: []string{"h264"}, MaxBitDepth: 8}
	if got := f.Key(); got != " (fits 720p 4.0 Mbps h264 8-bit)" {
		t.Errorf("key %q", got)
	}
	for _, c := range []struct {
		title, res string
		k          float64
		ok         bool
	}{
		{"Movie.2020.720p.WEB-DL.H264", "720p", 3500, true},
		{"Movie.2020.720p.WEB-DL.H264", "720p", 4600, true}, // the sound may add up to 700
		{"Movie.2020.720p.WEB-DL.H264", "720p", 5000, false},
		{"Movie.2020.1080p.WEB-DL.H264", "1080p", 3000, false},
		{"Movie.2020.720p.WEB.x265", "720p", 2000, false},
		{"Movie.2020.720p.WEB.10bit.H264", "720p", 2000, false},
		{"Movie.2020.WEB", "", 0, true}, // unknown: the opened file decides
	} {
		if got := f.Release(c.title, c.res, c.k) == ""; got != c.ok {
			t.Errorf("%s %s %.0f: fits=%v", c.title, c.res, c.k, got)
		}
	}
	mi := func(codec string, h, depth, k int) *catalog.MediaInfo {
		return &catalog.MediaInfo{BitrateK: k, Streams: []catalog.Stream{{Type: 1, Codec: codec, Height: h, BitDepth: depth}}}
	}
	if f.Media(mi("h264", 720, 8, 3800)) != "" || f.Media(mi("hevc", 720, 8, 3000)) == "" ||
		f.Media(mi("h264", 1080, 8, 3000)) == "" || f.Media(mi("h264", 720, 8, 6000)) == "" {
		t.Error("Media")
	}
	if !(Fit{}).Zero() || f.Zero() {
		t.Error("Zero")
	}
	if !OverBitrate(400, 300) || OverBitrate(370, 300) {
		t.Error("a low limit leaves little room for sound")
	}
}
