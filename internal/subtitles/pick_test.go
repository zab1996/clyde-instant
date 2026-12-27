package subtitles

import (
	"context"
	"os"
	"strings"
	"testing"
)

// A player picked the file's own English track: English is downloaded
// though the file has it (Fetch skips it then), once per release.
func TestFetchLanguageIgnoresTheFilesOwn(t *testing.T) {
	fetches := 0
	p := &fakeProvider{name: "SubDL", cands: []Candidate{cand("SubDL", "Film.2020.WEB", []byte(srt), nil, &fetches)}}
	s := newService(t, p)
	q := Query{IMDbID: "tt1", Title: "Film", Year: 2020, Release: "Film.2020.WEB"}
	if got, _ := s.Fetch(context.Background(), q, []string{"eng"}); len(got) != 0 || fetches != 0 {
		t.Fatalf("Fetch downloaded the file's own language: %v", got)
	}
	sc, err := s.FetchLanguage(context.Background(), q, "eng")
	if err != nil || sc == nil || sc.Lang.Code1 != "en" || fetches != 1 {
		t.Fatalf("%v %v fetches=%d", sc, err, fetches)
	}
	if sc, _ := s.FetchLanguage(context.Background(), q, "en"); sc == nil || fetches != 1 {
		t.Fatalf("downloaded again: fetches=%d", fetches)
	}
}

// Plex's subtitle search: results to pick from; the one picked replaces the
// saved subtitle in its language.
func TestOffersAndTake(t *testing.T) {
	fetches := 0
	p := &fakeProvider{name: "SubDL", cands: []Candidate{
		cand("SubDL", "Film.2020.WEB", []byte(srt), nil, &fetches),
		cand("SubDL", "Film.2020.BluRay", []byte(strings.Replace(srt, "Hello", "Picked", 1)), nil, &fetches),
	}}
	s := newService(t, p)
	q := Query{IMDbID: "tt1", Title: "Film", Year: 2020, Release: "Film.2020.WEB"}
	if _, err := s.Fetch(context.Background(), q, nil); err != nil || fetches != 1 {
		t.Fatalf("fetch: %v %d", err, fetches)
	}
	offers := s.Offers(context.Background(), q, "en")
	if len(offers) != 2 {
		t.Fatalf("%d offers", len(offers))
	}
	var bluray Offer
	for _, o := range offers {
		if strings.Contains(o.Release, "BluRay") {
			bluray = o
		}
	}
	if _, err := s.Take(context.Background(), q, bluray); err != nil {
		t.Fatal(err)
	}
	have := s.Cached(q)
	if len(have) != 1 {
		t.Fatalf("%d saved", len(have))
	}
	data, _ := os.ReadFile(have[0].Path)
	if !strings.Contains(string(data), "Picked") || have[0].Release != "Film.2020.BluRay" {
		t.Errorf("saved %s: %q", have[0].Release, data)
	}
	if _, err := s.Take(context.Background(), q, Offer{}); err == nil {
		t.Error("an empty offer was taken")
	}
}
