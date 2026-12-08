package resolve

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/scrape"
)

type fakeUsenet struct {
	results  []scrape.Result
	broken   map[string]bool
	opened   []string
	searches int
}

func (f *fakeUsenet) Ready() bool { return true }
func (f *fakeUsenet) Search(_ context.Context, _ Movie, found func([]scrape.Result)) error {
	f.searches++
	found(f.results)
	return nil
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

// Opening a title again, switching Version or failing over reuses the
// search; a title with nothing found is not searched again either.
func TestSearchIsCached(t *testing.T) {
	title := "Inception.2010.1080p.WEB-DL.DD5.1.H264-FGT"
	u := &fakeUsenet{results: []scrape.Result{{Title: title, SizeGB: 6, Source: "Newznab - Geek", NZBURL: "u"}}}
	r := New(scrape.NewTorrentio(), nil, rank.Settings{FilterTrash: true, ExactTitlePasses: true})
	r.Usenet = u
	m := Movie{IMDbID: "tt1375666", Title: "Inception", Year: 2010, Runtime: 148}
	v := rank.Version{"max_resolution": "1080p", "resolution_wanted": "<=", "language_code": "en"}
	if _, err := r.Resolve(context.Background(), m, "1080p", v); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Resolve(context.Background(), m, "Another Version", v); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Again(context.Background(), m, "1080p", v, "", title); err != nil {
		t.Fatal(err)
	}
	if u.searches != 1 {
		t.Fatalf("searched %d times, want 1", u.searches)
	}

	empty := &fakeUsenet{}
	r2 := New(scrape.NewTorrentio(), nil, rank.Settings{})
	r2.Usenet = empty
	for range 3 {
		if _, err := r2.Resolve(context.Background(), m, "1080p", v); err == nil {
			t.Fatal("nothing to find, want an error")
		}
	}
	if empty.searches != 1 {
		t.Fatalf("empty title searched %d times, want 1", empty.searches)
	}
}

func TestOptionsNarrowTheRanking(t *testing.T) {
	best := "Inception.2010.1080p.BluRay.DTS.x264-SPARKS"
	browser := "Inception.2010.1080p.WEBRip.x264.AAC-[YTS.MX]"
	other := "Inception.2010.720p.WEB-DL.AAC2.0.H.264-GRP"
	u := &fakeUsenet{results: []scrape.Result{
		{Title: best, SizeGB: 10, Source: "Newznab - Geek", NZBURL: "u1"},
		{Title: other, SizeGB: 3, Source: "Newznab - Geek", NZBURL: "u3"},
		{Title: browser, SizeGB: 2, Source: "Newznab - Geek", NZBURL: "u2"},
	}}
	r := New(scrape.NewTorrentio(), nil, rank.Settings{FilterTrash: true, ExactTitlePasses: true})
	r.Usenet = u
	m := Movie{IMDbID: "tt1375666", Title: "Inception", Year: 2010, Runtime: 148}
	v := rank.Version{"max_resolution": "1080p", "resolution_wanted": "<=", "language_code": "en"}
	opts := Options{Key: " (browser)", Exclude: map[string]bool{},
		Allow: func(title, _ string) (bool, string, float64) {
			if strings.Contains(title, "DTS") {
				return false, "Browser cannot play the audio (DTS)", 0
			}
			if strings.Contains(title, "YTS") {
				return true, "", 1000
			}
			return true, "", 0
		}}
	got, err := r.ResolveWith(context.Background(), m, "1080p", v, opts)
	if err != nil || got.Release != browser {
		t.Fatalf("got %+v, %v; want the bonus release", got, err)
	}
	if rec := r.Records()[0]; rec.Client != "browser" || rec.TopPick != best || !strings.Contains(rec.TopPickWhy, "DTS") {
		t.Fatalf("record should say the Version's top pick and why: %+v", rec)
	}
	r.ForgetPicks()
	opts.Exclude[browser] = true
	got, err = r.ResolveWith(context.Background(), m, "1080p", v, opts)
	if err != nil || got.Release != other {
		t.Fatalf("after excluding it: %+v, %v; want %s", got, err, other)
	}
	got, err = r.Resolve(context.Background(), m, "1080p", v)
	if err != nil || got.Release != best {
		t.Fatalf("apps: %+v, %v; want the Version's own pick", got, err)
	}
}

// A torrent turned down by Accept is not tried again under another name.
func TestAcceptRefusalSkipsSameTorrent(t *testing.T) {
	r := New(scrape.NewTorrentio(), nil, rank.Settings{FilterTrash: true, ExactTitlePasses: true})
	tried := map[string]int{}
	u := &fakeUsenet{results: []scrape.Result{
		{Title: "Inception.2010.1080p.BluRay.x264-AAA", SizeGB: 9, Source: "Newznab - Geek", NZBURL: "1"},
		{Title: "Inception.2010.1080p.WEB-DL.x264-BBB", SizeGB: 5, Source: "Newznab - Geek", NZBURL: "2"},
	}}
	r.Usenet = u
	m := Movie{IMDbID: "tt1375666", Title: "Inception", Year: 2010, Runtime: 148}
	v := rank.Version{"max_resolution": "1080p", "resolution_wanted": "<=", "language_code": "en"}
	got, err := r.ResolveWith(context.Background(), m, "1080p", v, Options{MaxAccept: 4,
		Accept: func(_ context.Context, res *Resolution) error {
			tried[res.Release]++
			if strings.Contains(res.Release, "AAA") {
				return errors.New("audio ac3")
			}
			return nil
		}})
	if err != nil || got.Release != "Inception.2010.1080p.WEB-DL.x264-BBB" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if tried["Inception.2010.1080p.BluRay.x264-AAA"] != 1 {
		t.Fatalf("Accept saw release names %v (the name must be set before Accept)", tried)
	}
}

// A Version that plays nothing hands over to its fallback, as in Clyde;
// chains are followed and loops end.
func TestFallbackVersion(t *testing.T) {
	u := &fakeUsenet{results: []scrape.Result{
		{Title: "Inception.2010.720p.BluRay.x264-SPARKS", SizeGB: 4, Source: "Newznab - Geek", NZBURL: "u"},
	}}
	r := New(scrape.NewTorrentio(), nil, rank.Settings{FilterTrash: true, ExactTitlePasses: true})
	r.Usenet = u
	m := Movie{IMDbID: "tt1375666", Title: "Inception", Year: 2010, Runtime: 148}
	versions := map[string]rank.Version{
		"1080p":         {"max_resolution": "1080p", "resolution_wanted": "==", "fallback_version": "720 and below"},
		"720 and below": {"max_resolution": "720p", "resolution_wanted": "<=", "fallback_version": "None"},
		"loop A":        {"max_resolution": "2160p", "resolution_wanted": "==", "fallback_version": "loop B"},
		"loop B":        {"max_resolution": "2160p", "resolution_wanted": "==", "fallback_version": "loop A"},
	}
	lookup := func(n string) (rank.Version, bool) { v, ok := versions[n]; return v, ok }
	got, used, err := r.ResolveFallback(context.Background(), m, "1080p", versions["1080p"], lookup, Options{})
	if err != nil || used != "720 and below" || got.Release != "Inception.2010.720p.BluRay.x264-SPARKS" {
		t.Fatalf("got %+v via %q, %v", got, used, err)
	}
	rec := r.Records()[0]
	if rec.Version != "720 and below" || rec.FallbackFrom != "1080p" || rec.FallbackWhy == "" {
		t.Fatalf("record should name the fallback and why: %+v", rec)
	}
	if first := r.Records()[1]; first.Next != "720 and below" || first.Err == "" {
		t.Errorf("the first Version's record should say what came next: %+v", first)
	}
	if rec.Next != "" {
		t.Error("nothing comes after the one that played")
	}
	if _, _, err := r.ResolveFallback(context.Background(), m, "loop A", versions["loop A"], lookup, Options{}); err == nil {
		t.Fatal("a loop of Versions with nothing playable must end in an error")
	}
}

// slowUsenet answers after the torrent scrapers have.
type slowUsenet struct{ *fakeUsenet }

func (s slowUsenet) Search(ctx context.Context, m Movie, found func([]scrape.Result)) error {
	time.Sleep(30 * time.Millisecond)
	return s.fakeUsenet.Search(ctx, m, found)
}

// A season pack is opened for the wanted episode, also when the indexers
// answer last: without it the pack's largest file would play.
func TestUsenetResultsCarryTheEpisode(t *testing.T) {
	r := New(scrape.NewTorrentio(), nil, rank.Settings{})
	r.Usenet = slowUsenet{&fakeUsenet{results: []scrape.Result{{Title: "Show.S02.1080p.WEB-DL", NZBURL: "u"}}}}
	f, err := r.searchFor(Movie{IMDbID: "tt1", Title: "Show", Season: 2, Episode: 3, Absolute: 15}).all(context.Background())
	nzbs := f.nzbs
	if err != nil || len(nzbs) != 1 {
		t.Fatalf("%v, %v", nzbs, err)
	}
	if n := nzbs[0]; n.Season != 2 || n.Episode != 3 || n.Absolute != 15 {
		t.Errorf("result is for S%02dE%02d (%d), want S02E03 (15)", n.Season, n.Episode, n.Absolute)
	}
}

// copies is a Usenet whose stream URLs name the NZB, as each opened copy
// gets its own.
type copies struct{ *fakeUsenet }

func (c copies) Open(ctx context.Context, r scrape.Result) (*Resolution, error) {
	res, err := c.fakeUsenet.Open(ctx, r)
	if res != nil {
		res.URL += "?" + r.NZBURL
	}
	return res, err
}

// A copy that broke during play is left out when the release is looked for
// again: another indexer's copy of the same release takes over.
func TestBrokenCopyIsLeftOut(t *testing.T) {
	title := "Inception.2010.1080p.BluRay.x264-SPARKS"
	u := copies{&fakeUsenet{results: []scrape.Result{
		{Title: title, SizeGB: 10, Source: "Geek", NZBURL: "geek"},
		{Title: title, SizeGB: 10, Source: "Slug", NZBURL: "slug"},
	}}}
	r := New(scrape.NewTorrentio(), nil, rank.Settings{})
	r.Usenet = u
	v := rank.Version{"max_resolution": "1080p"}
	first, err := r.Resolve(context.Background(), inception, "v", v)
	if err != nil {
		t.Fatal(err)
	}
	r.Broke(first.URL)
	again, err := r.Again(context.Background(), inception, "v", v, "", title)
	if err != nil {
		t.Fatal(err)
	}
	if again.URL == first.URL {
		t.Errorf("the broken copy was opened again: %s", again.URL)
	}
	r.Broke("http://not-ours") // unknown links change nothing
}
