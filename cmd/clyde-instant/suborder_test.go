package main

import (
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/tvdb"
)

// Solo Leveling: TMDB one season of 25, TheTVDB 12 + 13 plus a special.
func TestByPositionSplitCour(t *testing.T) {
	sh := &catalog.Show{Seasons: []*catalog.Season{{Number: 0, Episodes: 1}, {Number: 1, Episodes: 25}}}
	eps := []tvdb.Episode{{Season: 0, Number: 1}}
	for e := 1; e <= 12; e++ {
		eps = append(eps, tvdb.Episode{Season: 1, Number: e})
	}
	for e := 1; e <= 13; e++ {
		eps = append(eps, tvdb.Episode{Season: 2, Number: e})
	}
	m := byPosition(tmdbOrder(sh), eps)
	if got := m[[2]int{1, 15}]; got != [2]int{2, 3} {
		t.Fatalf("S01E15 -> %v, want S02E03", got)
	}
	if _, ok := m[[2]int{1, 12}]; ok {
		t.Error("S01E12 is the same in both orders and should not be mapped")
	}
	// Orders holding different episodes are not paired at all.
	if m := byPosition(tmdbOrder(sh), eps[:10]); m != nil {
		t.Errorf("mapped a TheTVDB order 16 episodes short: %v", m)
	}
}
