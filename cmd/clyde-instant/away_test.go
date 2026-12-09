package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/pms"
	"github.com/zab1996/clyde-instant/internal/rank"
)

// Away from home a person gets their own away Version; else their own
// Version if they have one; else everyone's away Version; else as at home.
func TestVersionAwayFromHome(t *testing.T) {
	dir := t.TempDir()
	store, err := config.Open(filepath.Join(dir, "config.json"), func() config.Config { return config.Defaults(dir) })
	if err != nil {
		t.Fatal(err)
	}
	od := &onDemand{cfg: store, versions: map[string]rank.Version{"4k": {}, "1080p": {}, "720p": {}, "kids": {}}}
	od.settings.ActiveVersion = "4k"
	set := func(user, away map[string]string) {
		if err := store.Update(func(c *config.Config) error { c.UserVersions, c.AwayVersions = user, away; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	got := func(viewer int64, away bool) string {
		return od.versionName(pms.RequestContext(context.Background(), viewer, away))
	}
	set(nil, nil)
	if got(2, true) != "4k" {
		t.Error("nothing set away: as at home")
	}
	set(map[string]string{"3": "kids"}, map[string]string{"*": "1080p", "4": "720p"})
	for _, c := range []struct {
		viewer int64
		away   bool
		want   string
	}{
		{2, false, "4k"},   // at home: everyone's
		{2, true, "1080p"}, // away: everyone's away
		{0, true, "1080p"}, // unknown viewer away
		{3, false, "kids"}, // own Version at home
		{3, true, "kids"},  // own Version kept away without an own away one
		{4, false, "4k"},   // own away Version only applies away
		{4, true, "720p"},  // own away Version
	} {
		if g := got(c.viewer, c.away); g != c.want {
			t.Errorf("viewer %d away=%v: %s, want %s", c.viewer, c.away, g, c.want)
		}
	}
	// A deleted away Version falls back to the rule's next step.
	set(nil, map[string]string{"*": "gone"})
	if got(2, true) != "4k" {
		t.Error("a missing away Version should mean as at home")
	}
	// Renaming a Version moves the away choices with it.
	set(nil, map[string]string{"*": "1080p", "4": "1080p"})
	if err := od.moveUsers("1080p", "HD"); err != nil {
		t.Fatal(err)
	}
	if a := store.Get().AwayVersions; a["*"] != "HD" || a["4"] != "HD" {
		t.Errorf("away Versions after rename: %v", a)
	}
}
