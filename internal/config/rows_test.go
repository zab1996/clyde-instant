package config

import (
	"path/filepath"
	"testing"
)

// Removing every row is a choice: it must survive a restart.
func TestNoRowsSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	seed := func() Config { return Defaults(t.TempDir()) }
	s, err := Open(path, seed)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(c *Config) error {
		c.SetRows("movies", "", "", []LibraryRow{})
		c.SetRows("tv", "2", "Alex", []LibraryRow{})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(path, seed); err != nil {
		t.Fatal(err)
	}
	c := s.Get()
	if n := len(c.RowsFor("movies")); n != 0 {
		t.Errorf("%d movie rows came back", n)
	}
	if rows, own := c.RowsForUser("tv", "2"); !own || len(rows) != 0 {
		t.Errorf("Alex's empty TV rows came back: %v own=%v", rows, own)
	}
	if rows, own := c.RowsForUser("tv", "1"); own || len(rows) != len(DefaultTVRows()) {
		t.Error("others keep the defaults")
	}
}
