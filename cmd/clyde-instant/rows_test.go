package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zab1996/clyde-instant/internal/config"
)

// The account behind the app's token decides whose rows a library shows.
func TestLibraryRowsFollowTheViewer(t *testing.T) {
	dir := t.TempDir()
	store, err := config.Open(filepath.Join(dir, "config.json"), func() config.Config { return config.Defaults(dir) })
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(c *config.Config) error {
		everyone := []config.LibraryRow{{ID: "continue", Title: "Continue Watching", Kind: "continue", Enabled: true}}
		c.SetRows("movies", "", "", everyone)
		c.SetRows("tv", "", "", everyone)
		c.SetRows("movies", "2", "Alex", []config.LibraryRow{{ID: "x", Title: "Alex's", Kind: "continue", Enabled: true}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	od := &onDemand{cfg: store}
	rows := od.libraryRows(nil, nil, func(_ context.Context, token string) int64 { return map[string]int64{"owner": 1, "alex": 2}[token] }, false)
	for token, want := range map[string]string{"owner": "Continue Watching", "alex": "Alex's", "unknown": "Continue Watching"} {
		if got := rows(context.Background(), "movies", token); len(got) != 1 || got[0].Title != want {
			t.Errorf("%s sees %+v, want %s", token, got, want)
		}
	}
	if got := rows(context.Background(), "tv", "alex"); len(got) != 1 || got[0].Title != "Continue Watching" {
		t.Errorf("Alex's TV Shows should follow everyone: %+v", got)
	}
}
