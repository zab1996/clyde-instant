package resolve

import (
	"context"
	"errors"
	"testing"

	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/scrape"
)

type fakeUsenet struct {
	results []scrape.Result
	broken  map[string]bool
	opened  []string
}

func (f *fakeUsenet) Ready() bool { return true }
func (f *fakeUsenet) Search(context.Context, Movie) ([]scrape.Result, error) {
	return f.results, nil
}
func (f *fakeUsenet) Open(_ context.Context, r scrape.Result) (*Resolution, error) {
	f.opened = append(f.opened, r.Title)
	if f.broken[r.Title] {
		return nil, errors.New("health check: article missing")
	}
	return &Resolution{URL: "http://127.0.0.1/x/" + r.Title, Provider: "usenet"}, nil
}

func TestUsenetOnly(t *testing.T) {
	best := "Inception.2010.1080p.BluRay.x264-SPARKS"
	next := "Inception.2010.1080p.WEB-DL.DD5.1.H264-FGT"
	u := &fakeUsenet{broken: map[string]bool{best: true}, results: []scrape.Result{
		{Title: next, SizeGB: 6, Source: "Newznab - Geek", NZBURL: "u2"},
		{Title: best, SizeGB: 10, Source: "Newznab - Geek", NZBURL: "u1"},
	}}
	r := New(scrape.NewTorrentio(), nil, rank.Settings{FilterTrash: true, ExactTitlePasses: true})
	r.Usenet = u
	v := rank.Version{"max_resolution": "1080p", "resolution_wanted": "<=", "language_code": "en"}
	got, err := r.Resolve(context.Background(), Movie{IMDbID: "tt1375666", Title: "Inception", Year: 2010, Runtime: 148}, "1080p", v)
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != "usenet" || len(u.opened) != 2 || got.Release != u.opened[1] {
		t.Errorf("got %+v after opening %v", got, u.opened)
	}
	rec := r.Records()[0]
	if rec.Provider != "usenet" || len(rec.Attempts) != 2 || rec.Attempts[0].Result == "" {
		t.Errorf("record %+v", rec)
	}
}
