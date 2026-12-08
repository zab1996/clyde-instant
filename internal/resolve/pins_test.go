package resolve

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/scrape"
)

func TestPinnedReleaseIsTriedFirst(t *testing.T) {
	best := "Inception.2010.1080p.BluRay.x264-SPARKS"
	pinned := "Inception.2010.1080p.WEB-DL.DD5.1.H264-FGT"
	u := &fakeUsenet{results: []scrape.Result{
		{Title: pinned, SizeGB: 6, Source: "Newznab - Geek", NZBURL: "u2"},
		{Title: best, SizeGB: 10, Source: "Newznab - Geek", NZBURL: "u1"},
	}}
	path := filepath.Join(t.TempDir(), "pins.json")
	pins, err := LoadPins(path)
	if err != nil {
		t.Fatal(err)
	}
	m := Movie{IMDbID: "tt1375666", Title: "Inception", Year: 2010, Runtime: 148}
	if err := pins.Set(TitleKey(m), pinned); err != nil {
		t.Fatal(err)
	}
	r := New(scrape.NewTorrentio(), nil, rank.Settings{FilterTrash: true, ExactTitlePasses: true})
	r.Usenet = u
	r.Pins, _ = LoadPins(path) // read back from disk
	v := rank.Version{"max_resolution": "1080p", "resolution_wanted": "<=", "language_code": "en"}
	got, err := r.Resolve(context.Background(), m, "1080p", v)
	if err != nil {
		t.Fatal(err)
	}
	if got.Release != pinned || len(u.opened) != 1 {
		t.Errorf("played %q after opening %v", got.Release, u.opened)
	}
	if rec := r.Records()[0]; rec.Pinned != pinned || !rec.PinFound || rec.Ranked[0].Title != pinned {
		t.Errorf("record %+v", rec)
	}

	// A broken pin falls back to the ranking.
	u.broken, u.opened = map[string]bool{pinned: true}, nil
	r.ForgetPicks()
	if got, err = r.Resolve(context.Background(), m, "1080p", v); err != nil || got.Release != best {
		t.Errorf("broken pin: %+v %v", got, err)
	}
	// Unpinned: the Version's order again.
	if err := r.Pins.Set(TitleKey(m), ""); err != nil {
		t.Fatal(err)
	}
	u.broken, u.opened = nil, nil
	r.ForgetPicks()
	if got, _ = r.Resolve(context.Background(), m, "1080p", v); got.Release != best {
		t.Errorf("unpinned played %q", got.Release)
	}
}

// Fits narrows the ranking to releases a player takes as they are.
func TestFitsNarrowsTheRanking(t *testing.T) {
	big := "Inception.2010.1080p.BluRay.x264-SPARKS"
	small := "Inception.2010.720p.BluRay.x264-SPARKS"
	u := &fakeUsenet{results: []scrape.Result{
		{Title: big, SizeGB: 10, Source: "Newznab - Geek", NZBURL: "u1"},
		{Title: small, SizeGB: 4, Source: "Newznab - Geek", NZBURL: "u2"},
	}}
	r := New(scrape.NewTorrentio(), nil, rank.Settings{FilterTrash: true, ExactTitlePasses: true})
	r.Usenet = u
	v := rank.Version{"max_resolution": "1080p", "resolution_wanted": "<=", "language_code": "en"}
	m := Movie{IMDbID: "tt1375666", Title: "Inception", Year: 2010, Runtime: 148}
	opts := Options{Key: " (fits 720p)", Fits: func(rel *rank.Release) string {
		if rel.Parsed.Resolution == "1080p" {
			return "Larger than this player asked for"
		}
		return ""
	}}
	got, err := r.ResolveWith(context.Background(), m, "1080p", v, opts)
	if err != nil || got.Release != small || len(u.opened) != 1 {
		t.Fatalf("got %+v %v after opening %v", got, err, u.opened)
	}
	if rec := r.Records()[0]; rec.Client != "fits 720p" || len(rec.Rejected) == 0 {
		t.Errorf("record %+v", rec)
	}
}
