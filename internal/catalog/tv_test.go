package catalog

import "testing"

func TestKeys(t *testing.T) {
	for _, tc := range []struct{ tmdb, s, e int }{{1396, 2, 3}, {37854, 1, 1122}, {999999, 999, 9999}, {1, 0, 1}} {
		k, a, b, c := ParseKey(EpisodeKey(tc.tmdb, tc.s, tc.e))
		if k != KindEpisode || a != tc.tmdb || b != tc.s || c != tc.e {
			t.Errorf("episode %v -> %v %d %d %d", tc, k, a, b, c)
		}
		k, a, b, _ = ParseKey(SeasonKey(tc.tmdb, tc.s))
		if k != KindSeason || a != tc.tmdb || b != tc.s {
			t.Errorf("season %v", tc)
		}
		if k, a, _, _ = ParseKey(ShowKey(tc.tmdb)); k != KindShow || a != tc.tmdb {
			t.Errorf("show %v", tc)
		}
		if EpisodeKey(tc.tmdb, tc.s, tc.e) >= 1<<53 {
			t.Errorf("key over 2^53: %v", tc)
		}
	}
	if k, _, _, _ := ParseKey(10_000_603); k != KindOther {
		t.Error("movie key parsed as TV")
	}
}
