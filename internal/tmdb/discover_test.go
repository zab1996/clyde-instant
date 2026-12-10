package tmdb

import "testing"

// "Newest" must start at titles that are out and that someone has seen:
// TMDB's newest are next year's films and festival titles with no votes,
// which the library hides, leaving the row empty.
func TestNewestStartsAtWhatIsOut(t *testing.T) {
	q := Discover{Genre: 99, Sort: "newest", Until: "2026-12-10"}.Values()
	if got := q.Get("primary_release_date.lte"); got != "2026-12-10" {
		t.Errorf("primary_release_date.lte = %q", got)
	}
	if got := q.Get("vote_count.gte"); got != "30" {
		t.Errorf("vote_count.gte = %q", got)
	}
	tv := Discover{TV: true, Sort: "newest", Until: "2026-12-10", YearTo: 2020}.Values()
	if got := tv.Get("first_air_date.lte"); got != "2020-12-31" {
		t.Errorf("an earlier year limit must win, got %q", got)
	}
	if got := (Discover{Sort: "newest", MinVotes: 5}).Values().Get("vote_count.gte"); got != "5" {
		t.Errorf("a row's own minimum must win, got %q", got)
	}
}
