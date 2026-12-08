package webui

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/config"
)

func TestRowsPerViewer(t *testing.T) {
	s, _, h, cookie := newTest(t)
	s.Viewers = func(context.Context) ([]Viewer, error) {
		return []Viewer{{ID: "1", Name: "Owner"}, {ID: "2", Name: "Alex"}}, nil
	}
	save := func(user, action string, extra url.Values) string {
		form := url.Values{"return": {"/instant/users?user=" + user}, "library": {"movies"}, "user": {user}, "action": {action}}
		for k, v := range extra {
			form[k] = v
		}
		loc, _ := url.QueryUnescape(post(t, h, cookie, "/instant/settings/rows", form).Header().Get("Location"))
		return loc
	}
	if loc := save("2", "toggle", url.Values{"id": {"trending"}}); !strings.Contains(loc, "user=2") {
		t.Errorf("a save should return to the same person: %s", loc)
	}
	enabled := func(user, id string) bool {
		rows, _ := s.Config.Get().RowsForUser("movies", user)
		for _, r := range rows {
			if r.ID == id {
				return r.Enabled
			}
		}
		return false
	}
	if enabled("2", "trending") || !enabled("1", "trending") || !enabled("", "trending") {
		t.Fatal("only Alex's Trending should be off")
	}
	if _, own := s.Config.Get().RowsForUser("tv", "2"); own {
		t.Error("changing Movies must leave Alex's TV Shows following everyone")
	}
	save("", "toggle", url.Values{"id": {"popular"}})
	if enabled("1", "popular") || !enabled("2", "popular") {
		t.Error("everyone's change reaches those who follow it, not Alex")
	}
	if loc := save("99", "toggle", url.Values{"id": {"popular"}}); !strings.Contains(loc, "Not saved") {
		t.Errorf("an unknown person should be refused: %s", loc)
	}
	save("2", "reset", nil)
	if rows, own := s.Config.Get().RowsForUser("movies", "2"); own || len(s.Config.Get().Rows.Users) != 0 || len(rows) == 0 {
		t.Error("Alex should follow everyone again")
	}
}

func TestReorderKeepsEveryRow(t *testing.T) {
	rows := []config.LibraryRow{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	got := ""
	for _, r := range reorder(rows, []string{"c", "gone", "a", "a"}) {
		got += r.ID
	}
	if got != "cab" {
		t.Fatalf("got %s, want cab", got)
	}
}
