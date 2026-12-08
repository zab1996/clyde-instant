package catalog

import "testing"

func TestAudioFor(t *testing.T) {
	file := func(langs ...string) *MediaInfo {
		mi := &MediaInfo{Streams: []Stream{{Index: 0, Type: 1}}}
		for i, l := range langs {
			st := Stream{Index: i + 1, Type: 2, Language: l}
			if l == "eng-c" {
				st.Language, st.Title = "eng", "Director's Commentary"
			}
			mi.Streams = append(mi.Streams, st)
		}
		return mi
	}
	for _, tc := range []struct {
		what       string
		mi         *MediaInfo
		want, orig string
		index      int
	}{
		{"French dub first", file("fre", "eng"), "en", "en", 2},
		{"the film's own language first", file("jpn", "eng"), "en", "ja", 1},
		{"only other languages", file("fre", "ger"), "en", "en", 1},
		{"original when the wanted one is missing", file("fre", "kor"), "en", "ko", 2},
		{"unknown language", file("und", "eng"), "en", "en", 1},
		{"not the commentary", file("fre", "eng-c", "eng"), "en", "en", 3},
		{"nothing wanted", file("fre", "eng"), "", "", 1},
	} {
		if got := tc.mi.AudioFor(tc.want, tc.orig); got.Index != tc.index {
			t.Errorf("%s: track %d, want %d", tc.what, got.Index, tc.index)
		}
	}
	if (&MediaInfo{}).AudioFor("en") != nil {
		t.Error("a file without sound has no track")
	}
}
