package mdblist

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestPath(t *testing.T) {
	for in, want := range map[string]string{
		"https://mdblist.com/lists/linaspurinis/top-watched-movies-of-the-week":       "linaspurinis/top-watched-movies-of-the-week",
		"https://mdblist.com/lists/linaspurinis/top-watched-movies-of-the-week/json/": "linaspurinis/top-watched-movies-of-the-week",
		"mdblist.com/lists/a/b?sort=rank":                                             "a/b",
		" a/b ":                                                                       "a/b",
		"https://mdblist.com/":                                                        "",
		"https://example.com/a/b":                                                     "",
		"just-a-name":                                                                 "",
		"a/b/c":                                                                       "",
	} {
		if got := Path(in); got != want {
			t.Errorf("Path(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestItemsSplitsFilmsAndSeries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/lists/u/l/json" {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(`[{"id":569094,"adult":0,"mediatype":"movie"},{"id":1,"adult":1,"mediatype":"movie"},
			{"id":288672,"adult":0,"mediatype":"show"},{"id":0,"mediatype":"movie"},{"id":508965,"adult":0,"mediatype":"movie"}]`))
	}))
	defer srv.Close()
	old := Base
	Base = srv.URL
	defer func() { Base = old }()
	movies, shows, err := Items(context.Background(), "u/l")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(movies, []int{569094, 508965}) || !reflect.DeepEqual(shows, []int{288672}) {
		t.Fatalf("movies %v shows %v", movies, shows)
	}
	if _, _, err := Items(context.Background(), "u/missing"); err == nil {
		t.Fatal("a missing list should fail")
	}
}
