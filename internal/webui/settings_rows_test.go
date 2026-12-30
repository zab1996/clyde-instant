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

// One person's rows can be copied to another, to everyone, or to all.
func TestCopyRowsToOthers(t *testing.T) {
	s, _, h, cookie := newTest(t)
	s.Viewers = func(context.Context) ([]Viewer, error) {
		return []Viewer{{ID: "1", Name: "Owner"}, {ID: "2", Name: "Alex"}, {ID: "3", Name: "Sam"}}, nil
	}
	do := func(user string, form url.Values) string {
		form.Set("return", "/instant/users?user="+user)
		form.Set("library", "movies")
		form.Set("user", user)
		loc, _ := url.QueryUnescape(post(t, h, cookie, "/instant/settings/rows", form).Header().Get("Location"))
		return loc
	}
	do("2", url.Values{"action": {"toggle"}, "id": {"trending"}})
	do("2", url.Values{"action": {"add"}, "kind": {"tmdb_list"}, "list": {"8295"}, "title": {"Nineties"}})
	titles := func(section, user string) string {
		rows, _ := s.Config.Get().RowsForUser(section, user)
		var out []string
		for _, r := range rows {
			if r.Enabled {
				out = append(out, r.Title)
			}
		}
		return strings.Join(out, ",")
	}
	alex := titles("movies", "2")
	if loc := do("2", url.Values{"action": {"copy"}, "to": {"3"}}); !strings.Contains(loc, "copied to Sam") {
		t.Fatalf("copy to Sam: %s", loc)
	}
	if titles("movies", "3") != alex || !strings.Contains(alex, "Nineties") {
		t.Fatalf("Sam got %q, Alex has %q", titles("movies", "3"), alex)
	}
	if _, own := s.Config.Get().RowsForUser("tv", "3"); !own {
		t.Error("both libraries are copied")
	}
	if titles("movies", "1") == alex {
		t.Error("the owner was not asked for")
	}
	// Sam's copy is their own: a later change to Alex's does not reach it.
	do("2", url.Values{"action": {"toggle"}, "id": {"popular"}})
	if titles("movies", "3") != alex {
		t.Error("Sam's copy followed Alex's later change")
	}
	do("2", url.Values{"action": {"copy"}, "to": {"*"}})
	if titles("movies", "") != titles("movies", "2") {
		t.Error("copy to everyone")
	}
	if loc := do("", url.Values{"action": {"copy"}, "to": {"all"}}); !strings.Contains(loc, "copied to 3 people") {
		t.Errorf("copy everyone's to all: %s", loc)
	}
	if loc := do("2", url.Values{"action": {"copy"}, "to": {"2"}}); !strings.Contains(loc, "Not saved") {
		t.Errorf("copying to the same person should be refused: %s", loc)
	}
	if body := get200(t, h, cookie, "/instant/users?user=2"); !strings.Contains(body, "Copy rows") || !strings.Contains(body, `<option value="3">Sam</option>`) {
		t.Error("Users page lacks the Copy rows form")
	}
}

func TestCustomMixLanguageAndCountry(t *testing.T) {
	s, _, h, cookie := newTest(t)
	add := func(lang, country string) string {
		loc, _ := url.QueryUnescape(post(t, h, cookie, "/instant/settings/rows", url.Values{"return": {"/instant/users"}, "library": {"tv"},
			"action": {"add"}, "kind": {"discover"}, "title": {"K-drama"}, "language": {lang}, "country": {country}}).Header().Get("Location"))
		return loc
	}
	add("ko", "KR")
	rows := s.Config.Get().RowsFor("tv")
	if r := rows[len(rows)-1]; r.Title != "K-drama" || r.Language != "ko" || r.Country != "KR" {
		t.Errorf("row = %+v", r)
	}
	for _, bad := range [][2]string{{"korean", ""}, {"", "kr"}} {
		if loc := add(bad[0], bad[1]); !strings.Contains(loc, "Not saved") {
			t.Errorf("%v accepted: %s", bad, loc)
		}
	}
}

func TestRowHomeToggle(t *testing.T) {
	s, _, h, cookie := newTest(t)
	row := func() config.LibraryRow { return s.Config.Get().RowsFor("tv")[4] } // On the Air
	toggle := func() {
		post(t, h, cookie, "/instant/settings/rows", url.Values{"return": {"/instant/users"}, "library": {"tv"}, "action": {"toggle_home"}, "id": {"on_the_air"}})
	}
	for _, want := range []bool{true, false} {
		toggle()
		if r := row(); r.ID != "on_the_air" || r.OnHome("tv") != want || !r.Enabled {
			t.Errorf("row = %+v, want on Home %v and still in the library", r, want)
		}
	}
}
