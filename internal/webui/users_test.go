package webui

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/rank"
)

func TestUsersPageSetsVersions(t *testing.T) {
	s, app, h, cookie := newTest(t)
	s.Viewers = func(context.Context) ([]Viewer, error) {
		return []Viewer{{ID: "1", Name: "Owner"}, {ID: "2", Name: "Alex"}}, nil
	}
	app.versions["4k"] = rank.Version{"max_resolution": "2160p"}

	page := get200(t, h, cookie, "/instant/users?user=2")
	for _, want := range []string{"Alex plays with", "Same as everyone (1080p)", "Library rows", `name="library" value="movies"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	set := func(user, version string) {
		post(t, h, cookie, "/instant/users/version", url.Values{"user": {user}, "version": {version}})
	}
	set("2", "4k")
	if got := s.Config.Get().UserVersions["2"]; got != "4k" || app.active != "1080p" {
		t.Fatalf("Alex has %q, everyone %q", got, app.active)
	}
	if page := get200(t, h, cookie, "/instant/users?user=2"); !strings.Contains(page, `<option value="4k" selected>`) {
		t.Error("Alex's Version is not shown as chosen")
	}
	set("2", "nonsense")
	set("99", "4k")
	if got := s.Config.Get().UserVersions; len(got) != 1 || got["2"] != "4k" {
		t.Errorf("unknown Version or person saved: %v", got)
	}
	set("2", "")
	if got := s.Config.Get().UserVersions; len(got) != 0 {
		t.Errorf("Alex should follow everyone again: %v", got)
	}
	set("", "4k")
	if app.active != "4k" {
		t.Errorf("everyone has %q", app.active)
	}
}

// The Users page saves a Version for away from home, per person and for
// everyone; "Same as at home" removes it.
func TestUsersPageSetsAwayVersions(t *testing.T) {
	s, app, h, cookie := newTest(t)
	s.Viewers = func(context.Context) ([]Viewer, error) {
		return []Viewer{{ID: "1", Name: "Owner"}, {ID: "2", Name: "Alex"}}, nil
	}
	app.versions["4k"] = rank.Version{"max_resolution": "2160p"}
	save := func(user, version, away string) string {
		loc, _ := url.QueryUnescape(post(t, h, cookie, "/instant/users/version", url.Values{"user": {user}, "version": {version}, "away": {away}}).Header().Get("Location"))
		return loc
	}
	if page := get200(t, h, cookie, "/instant/users?user=2"); !strings.Contains(page, "Away from home, Alex plays with") {
		t.Error("the page lacks the away choice")
	}
	if loc := save("", "4k", "1080p"); !strings.Contains(loc, "Away from home: 1080p") {
		t.Errorf("everyone: %s", loc)
	}
	save("2", "", "4k")
	if a := s.Config.Get().AwayVersions; a["*"] != "1080p" || a["2"] != "4k" || app.active != "4k" {
		t.Fatalf("away %v, active %s", a, app.active)
	}
	if page := get200(t, h, cookie, "/instant/users?user=2"); !strings.Contains(page, `<option value="4k" selected>`) {
		t.Error("Alex's away Version is not shown as chosen")
	}
	if loc := save("2", "", "nonsense"); !strings.Contains(loc, "Not saved") {
		t.Errorf("unknown Version: %s", loc)
	}
	save("2", "", "")
	if _, ok := s.Config.Get().AwayVersions["2"]; ok {
		t.Error("Same as at home should remove Alex's away Version")
	}
}
