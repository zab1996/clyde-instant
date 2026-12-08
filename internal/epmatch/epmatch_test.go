package epmatch

import "testing"

func TestIs(t *testing.T) {
	for _, tc := range []struct {
		name string
		s, e int
		want bool
	}{
		{"Breaking.Bad.S02E03.1080p.mkv", 2, 3, true},
		{"Breaking.Bad.S02E13.1080p.mkv", 2, 3, false},
		{"Season 2/Breaking Bad - S02E03 - Bit by a Dead Bee.mkv", 2, 3, true},
		{"show.s02e02-e04.mkv", 2, 3, true},
		{"show.S02E02E03.mkv", 2, 3, true},
		{"show.S02E02E03E04.mkv", 2, 4, true},
		{"show.S02E02-04.mkv", 2, 3, true},
		{"show.S02E01-1080p.mkv", 2, 3, false},
		{"show.S02E01-720p.mkv", 2, 3, false},
		{"show.S02E01-10bit.mkv", 2, 3, false},
		{"show.2x03.hdtv.avi", 2, 3, true},
		{"show.S12E03.mkv", 2, 3, false},
		{"show.1080p.x264.mkv", 2, 3, false},
	} {
		if got := Is(tc.name, tc.s, tc.e); got != tc.want {
			t.Errorf("Is(%q, %d, %d) = %v", tc.name, tc.s, tc.e, got)
		}
	}
}

func TestIsAbsolute(t *testing.T) {
	for _, tc := range []struct {
		name string
		n    int
		want bool
	}{
		{"[AEOG][1080p] Dragon Ball - 001 [BD HEVC 10bit Dual Audio AC3][4E20879E].mkv", 1, true},
		{"Dragon Ball 001 Remaster (BDRip 1080p x264 AC3 Multi).mkv", 1, true},
		{"[StrefaDB]_001_dragon_ball_LektorPL.mp4", 1, true},
		{"[Sokudo] Dragon Ball S01E01 (001) [1080p BD AV1].mkv", 1, true},
		{"Dragon Ball 002 - 1280x960.mkv", 1, false},
		{"Show 1080p x264.mkv", 1080, false},
		{"Show.2008.mkv", 2008, false},
		{"Show - 153v2.mkv", 153, true},
	} {
		if got := IsAbsolute(tc.name, tc.n); got != tc.want {
			t.Errorf("IsAbsolute(%q, %d) = %v", tc.name, tc.n, got)
		}
	}
}
