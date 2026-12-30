package config

import (
	"os"
	"path/filepath"
	"testing"
)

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

// Updating from a version where Home had fixed rows leaves Home as it was,
// for everyone and for people with rows of their own; later changes stay.
func TestHomeSurvivesTheUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	old := `{"library_rows":{"movies":[{"id":"continue","title":"Continue Watching","kind":"continue","enabled":true},
		{"id":"trending","title":"Hot","kind":"trending","enabled":true},{"id":"popular","title":"Popular Movies","kind":"popular","enabled":false}],
		"tv":null,"users":{"2":{"name":"Alex","movies":null,"tv":[]}}}}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	home := func(s *Store, section, user string) (out string) {
		rows, _ := s.Get().RowsForUser(section, user)
		for _, r := range rows {
			if r.OnHome(section) && r.Kind != "continue" {
				name := r.Title
				if r.HomeTitle != "" {
					name = r.HomeTitle
				}
				out += name + "|"
			}
		}
		return out
	}
	open := func() *Store {
		s, err := Open(path, nil)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	if got := home(s, "movies", ""); got != "My List|Trending Now|Popular Movies|Recently Added Movies|" {
		t.Errorf("movies: %s", got)
	}
	if got := home(s, "tv", "2"); got != "Trending Shows|Popular Shows|" {
		t.Errorf("Alex's shows: %s", got)
	}
	for _, r := range s.Get().RowsFor("movies") {
		if (r.ID == "mylist" || r.ID == "recent") && r.Enabled {
			t.Errorf("%s is back in the library", r.ID)
		}
	}
	if s.Get().Rows.TV != nil {
		t.Error("untouched rows should stay the defaults")
	}
	// Removed after the update: gone for good, also after a restart.
	if err := s.Update(func(c *Config) error {
		c.SetRows("movies", "", "", []LibraryRow{{ID: "popular", Title: "Popular Movies", Kind: "popular", Enabled: true}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := home(open(), "movies", ""); got != "Popular Movies|" {
		t.Errorf("after a restart: %s", got)
	}
}

func TestFreshInstallCanTakeRowsOffHome(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	s, err := Open(path, func() Config { return Defaults(dir) })
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(c *Config) error { c.SetRows("tv", "", "", []LibraryRow{}); return nil }); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(path, nil); err != nil || len(s.Get().RowsFor("tv")) != 0 {
		t.Errorf("removed rows came back: %+v, %v", s.Get().Rows.TV, err)
	}
}
