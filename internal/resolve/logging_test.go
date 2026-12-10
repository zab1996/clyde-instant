package resolve

import (
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/rank"
)

func TestRejectedWhyCountsReasons(t *testing.T) {
	got := rejectedWhy([]Rejected{{"a", "Resolution too low (720p)"}, {"b", "Resolution too low (480p)"}, {"c", "Same title as a kept release"}})
	if got != "Resolution too low ×2; Same title as a kept release ×1" {
		t.Errorf("got %q", got)
	}
}

func TestScorePartsLargestFirst(t *testing.T) {
	got := scoreParts(rank.Breakdown{Similarity: 50, Resolution: 120, ForeignLanguagePenalty: -200})
	if !strings.HasPrefix(got, "foreign -200.0, resolution +120.0, similarity +50.0") {
		t.Errorf("got %q", got)
	}
}
