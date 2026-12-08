package compat

import (
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

func TestBurnedSubs(t *testing.T) {
	none := &catalog.MediaInfo{Streams: []catalog.Stream{{Type: 1}, {Type: 2, Language: "eng"}}}
	dutchTrack := &catalog.MediaInfo{Streams: []catalog.Stream{{Type: 1}, {Type: 2, Language: "eng"}, {Type: 3, Language: "dut"}}}
	for _, tc := range []struct {
		title string
		info  *catalog.MediaInfo
		want  string // viewer
		bad   bool
	}{
		{"Christmas With The Kranks (2004) - 1080p H264 Retail NL Subs", none, "en", true},
		{"Christmas With The Kranks (2004) - 1080p H264 Retail NL Subs", dutchTrack, "en", false},
		{"Movie.2004.1080p.BluRay.x264.Swesub-GRP", none, "en", true},
		{"Movie.2004.1080p.HC.HDRip.x264", none, "en", true},
		{"Movie.2004.KORSUB.1080p.WEB", none, "en", true},
		{"Movie.2004.NL.Subs.1080p", none, "nl", false},       // the viewer's own language
		{"Movie.2004.1080p.BluRay.x264-SPARKS", none, "en", false},
		{"Movie.2004.1080p.WEB.Multi.Subs", none, "en", false}, // not a language
		{"Movie.2004.1080p.WEB.ENG.Subs", none, "en", false},
		{"Movie.2004.1080p.WEB.No.Subs", none, "en", false},
	} {
		got := BurnedSubs(tc.title, tc.info, tc.want) != ""
		if got != tc.bad {
			t.Errorf("%q for %s: burned=%v, want %v", tc.title, tc.want, got, tc.bad)
		}
	}
}
