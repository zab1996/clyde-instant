package pms

import (
	"context"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

func TestShareRule(t *testing.T) {
	cases := []struct {
		spec, rating string
		want         bool
	}{
		{"", "R", true},
		{"contentRating<=PG-13", "PG", true},
		{"contentRating<=PG-13", "PG-13", true},
		{"contentRating<=PG-13", "R", false},
		{"contentRating<=PG-13", "", false},
		{"contentRating<<=TV-PG", "TV-14", false},
		{"contentRating<=PG", "TV-PG", true},
		{"contentRating=G%2CPG", "PG", true},
		{"contentRating=G,PG", "us/PG", true},
		{"contentRating=G,PG", "PG-13", false},
		{"contentRating=G,PG", "", false},
		{"contentRating!=R", "R", false},
		{"contentRating!=R", "TV-MA", false},
		{"contentRating!=R", "", true},
		{"label!=Kids", "R", true},
		{"contentRating!=R|label=Foo", "PG", true},
	}
	for _, c := range cases {
		if got := parseShareRule(c.spec).allows(c.rating); got != c.want {
			t.Errorf("%q allows %q = %v, want %v", c.spec, c.rating, got, c.want)
		}
	}
}

func TestPruneShared(t *testing.T) {
	ctx := withShareLimits(context.Background(), "contentRating<=PG-13", "contentRating!=TV-MA")
	hub := N("Hub", "Hub")
	hub.Add(N("Video", "Metadata", A("type", "movie"), A("contentRating", "PG")))
	hub.Add(N("Video", "Metadata", A("type", "movie"), A("contentRating", "R")))
	hub.Add(N("Directory", "Metadata", A("type", "show"), A("contentRating", "TV-MA")))
	hub.Add(N("Directory", "Metadata", A("type", "season")))
	root := Container().Add(hub)
	pruneShared(ctx, root)
	if n := len(root.Children[0].Children); n != 2 {
		t.Fatalf("kept %d, want 2 (PG film, season)", n)
	}
	if !mayWatch(ctx, &catalog.Movie{ContentRating: "PG-13"}) || mayWatch(ctx, &catalog.Movie{ContentRating: "R"}) {
		t.Error("mayWatch")
	}
	if !mayWatch(context.Background(), &catalog.Movie{ContentRating: "R"}) {
		t.Error("no limits must allow everything")
	}
}
