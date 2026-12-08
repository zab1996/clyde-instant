package resolve

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/debrid"
	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/scrape"
)

// refusing is a debrid account that takes nothing, so Usenet must answer.
type refusing struct {
	debrid.Provider
	asked chan struct{}
}

func (refusing) Name() string { return "realdebrid" }
func (p refusing) AddMagnet(context.Context, string) (*debrid.AddMagnetResult, error) {
	close(p.asked)
	return nil, errors.New("not cached")
}

// waiting is Usenet that only opens once the debrid account was asked: it
// answers at all only if both are tried at the same time.
type waiting struct {
	*fakeUsenet
	asked chan struct{}
}

func (w waiting) Open(ctx context.Context, res scrape.Result) (*Resolution, error) {
	select {
	case <-w.asked:
		return w.fakeUsenet.Open(ctx, res)
	case <-time.After(3 * time.Second):
		return nil, errors.New("debrid was not tried at the same time")
	}
}

type fixedSource []scrape.Result

func (fixedSource) Name() string                                                    { return "Torrentio_1" }
func (f fixedSource) Search(context.Context, scrape.Query) ([]scrape.Result, error) { return f, nil }

const hashA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestNoPreferenceBetweenDebridAndUsenet(t *testing.T) {
	asked := make(chan struct{})
	u := &fakeUsenet{results: []scrape.Result{
		{Title: "Inception.2010.1080p.BluRay.x264-SPARKS", SizeGB: 10, Source: "Other", NZBURL: "low"},
		{Title: "Inception.2010.1080p.BluRay.x264-SPARKS", SizeGB: 10, Source: "NZBGeek", NZBURL: "high"},
		{Title: "Inception.2010.1080p.WEB-DL.H264-NTB", SizeGB: 10, Source: "NZBGeek", NZBURL: "w"},
	}}
	r := New(scrape.NewTorrentio(), []debrid.Provider{refusing{asked: asked}}, rank.Settings{FilterTrash: true, ExactTitlePasses: true})
	r.Usenet = waiting{u, asked}
	r.Sources = func() []scrape.Source {
		return []scrape.Source{fixedSource{{Title: "Inception 2010 1080p BluRay x264-SPARKS mkv", SizeGB: 10, Source: "Torrentio_1 - x", InfoHash: hashA, Magnet: "m"},
			{Title: "Inception.2010.1080p.BluRay.x264-SPARKS.mkv", SizeGB: 10.2, Source: "Torrentio_1 - x", InfoHash: "b" + hashA[1:], Magnet: "m"}}}
	}
	m := Movie{IMDbID: "tt1375666", Title: "Inception", Year: 2010, Runtime: 148}
	v := rank.Version{"max_resolution": "1080p", "resolution_wanted": "<=", "language_code": "en",
		"enable_scraper_priorities": true, "NZBGeek_1": 40.0, "Torrentio_1": 35.0}
	got, err := r.Resolve(context.Background(), m, "1080p", v)
	if err != nil || got.Provider != "usenet" {
		t.Fatalf("got %+v, %v", got, err)
	}
	rec := r.Records()[0]
	top := rec.Ranked[0]
	if top.Title != "Inception.2010.1080p.BluRay.x264-SPARKS" || top.On != "debrid + Usenet" {
		t.Fatalf("the indexer's +40 should lead, with the torrent copy raced beside it: %+v", rec.Ranked)
	}
}

func TestPairingNeedsTheSameRelease(t *testing.T) {
	c := func(title, proto string, size float64) *rank.Candidate {
		return &rank.Candidate{Release: &rank.Release{Title: title}, RawSizeGB: size, Protocol: proto}
	}
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"Show S02E03 1080p WEB h264-ETHEL", "Show.S02E03.1080p.WEB.h264-ETHEL", 1},
		{"Show S02E03 1080p WEB h264-ETHEL", "Show.S02E03.1080p.WEB.h264-FLUX", 2},
		{"Show S02E03 1080p WEB h264-ETHEL", "Show.S02E04.1080p.WEB.h264-ETHEL", 2},
	} {
		a, b := c(tc.a, "", 2), c(tc.b, "nzb", 2)
		if got := pairUp([]*rank.Candidate{a, b}, map[*rank.Candidate]scrape.Result{a: {}, b: {}}); len(got) != tc.want {
			t.Errorf("%s / %s: %d releases, want %d", tc.a, tc.b, len(got), tc.want)
		}
	}
	if sameSize(15, 2) || !sameSize(10, 11) || !sameSize(0, 5) {
		t.Error("a 15 GB and a 2 GB file are different encodes whatever their names")
	}
}

func TestRenamePriority(t *testing.T) {
	v := rank.Version{"A_1": 40.0, "B_1": 10.0}
	if got, ok := RenamePriority(v, "A", "New", []string{"New", "B_1"}); !ok || got["New"] != 40.0 || got["A_1"] != nil || v["A_1"] != 40.0 {
		t.Errorf("moved: %v (was %v)", got, v)
	}
	if got, ok := RenamePriority(v, "A_1", "New", []string{"New", "A"}); !ok || got["New"] != 40.0 || got["A_1"] != 40.0 {
		t.Errorf("another one still uses the old name: %v", got)
	}
	for _, to := range []string{"B", "A_1"} {
		if _, ok := RenamePriority(v, "A", to, []string{to}); ok {
			t.Errorf("to %s: the Version already has that name", to)
		}
	}
	if _, ok := RenamePriority(v, "Unknown", "New", nil); ok {
		t.Error("no priority to move")
	}
}

type nyaaFeed struct{}

func (nyaaFeed) RoundTrip(r *http.Request) (*http.Response, error) {
	body := `<rss xmlns:nyaa="https://nyaa.si/xmlns/nyaa"><channel><item><title>[G] Show - 05</title><nyaa:infoHash>` + hashA + `</nyaa:infoHash><nyaa:size>1 GiB</nyaa:size></item></channel></rss>`
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
}

func TestNyaaResultsCarryTheOwnersName(t *testing.T) {
	c := scrape.NewTorrentio()
	c.HTTP = &http.Client{Transport: nyaaFeed{}}
	rs := New(c, nil, rank.Settings{}).nyaaResults(context.Background(), scrape.NyaaSource{Client: c, Instance: "Anime site"}, Movie{Title: "Show", Absolute: 5})
	if len(rs) == 0 || rs[0].Source != "Anime site" || scraperOf(rs[0]) != "nyaa" {
		t.Fatalf("%+v", rs)
	}
}

func TestSetPriorities(t *testing.T) {
	saved := map[string]any{"A_1": 7.5, "B": 3.0}
	v := rank.Version{"scraper_priorities": saved}
	SetPriorities(v, map[string]float64{"A": 7, "B": 4, "C": 5})
	got := v["scraper_priorities"].(map[string]any)
	if got["A_1"] != 7.5 || got["B"] != 4.0 || got["C"] != 5.0 || len(got) != 3 || saved["B"] != 3.0 {
		t.Errorf("got %v, saved %v", got, saved)
	}
	// "A" falls back to A_1's number until it is given its own.
	v = rank.Version{"A_1": 40.0}
	SetPriorities(v, map[string]float64{"A": 10, "A_1": 40})
	if Priority(v, "A") != 10 || Priority(v, "A_1") != 40 || versionSource(v, "A") != "A" {
		t.Errorf("got %v", v)
	}
}
