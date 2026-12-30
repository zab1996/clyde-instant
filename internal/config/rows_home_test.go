package config

import "testing"

// Without a choice, Home has what it always had; the choice is apart from
// whether the library shows the row.
func TestOnHome(t *testing.T) {
	onHome := func(section string, rows []LibraryRow) (out string) {
		for _, r := range rows {
			if r.OnHome(section) {
				out += r.ID + " "
			}
		}
		return out
	}
	if got := onHome("movies", DefaultMovieRows()); got != "continue mylist trending popular recent " {
		t.Errorf("movies on Home: %s", got)
	}
	if got := onHome("tv", DefaultTVRows()); got != "continue trending popular " {
		t.Errorf("shows on Home: %s", got)
	}
	yes, no := true, false
	for _, c := range []struct {
		name string
		row  LibraryRow
		want bool
	}{
		{"added by hand", LibraryRow{ID: "a1", Kind: "trending", Enabled: true}, false},
		{"added, put on Home only", LibraryRow{ID: "a1", Kind: "genre", Home: &yes}, true},
		{"taken off", LibraryRow{ID: "trending", Kind: "trending", Enabled: true, Home: &no}, false},
	} {
		if got := c.row.OnHome("movies"); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
