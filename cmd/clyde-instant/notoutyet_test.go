package main

import (
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// A film only in cinemas is not searched: every copy is a cam, even one
// named WEB-DL (Godzilla Minus Zero, 2026-12-09).
func TestFilmsInCinemasOnlyAreNotPlayed(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		m       *catalog.Movie
		blocked bool
	}{
		{&catalog.Movie{Title: "In cinemas", AvailableFrom: "2027-03-03"}, true},
		{&catalog.Movie{Title: "Digital tomorrow", AvailableFrom: "2026-12-10"}, false}, // shown a day early
		{&catalog.Movie{Title: "Out", AvailableFrom: "2026-01-01"}, false},
		{&catalog.Movie{Title: "No dates"}, false},
		{&catalog.Movie{Title: "Episode", AvailableFrom: "2027-01-01", Show: &catalog.Show{}}, false},
	} {
		if err := notOutYet(c.m, now); (err != nil) != c.blocked {
			t.Errorf("%s: err %v, blocked want %v", c.m.Title, err, c.blocked)
		}
	}
}
