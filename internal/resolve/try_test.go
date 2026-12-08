package resolve

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/debrid"
	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/scrape"
)

// account is a debrid account that, like TorBox, answers an add with the
// torrent it already has.
type account struct {
	debrid.Provider
	had    bool   // the torrent was there before
	status string // what it says about the torrent

	mu      sync.Mutex
	deleted int
}

func (*account) Name() string { return "torbox" }
func (*account) AddMagnet(context.Context, string) (*debrid.AddMagnetResult, error) {
	return &debrid.AddMagnetResult{ID: "7"}, nil
}
func (a *account) GetTorrentInfo(context.Context, string) (*debrid.TorrentInfo, error) {
	return &debrid.TorrentInfo{ID: "7", Status: a.status, Links: []string{"7:1"},
		Files: []debrid.File{{ID: 1, Path: "film.mkv", Bytes: 1 << 30}}}, nil
}
func (*account) SelectFiles(context.Context, string, string) error { return nil }
func (*account) UnrestrictLink(context.Context, string) (*debrid.UnrestrictResult, error) {
	return &debrid.UnrestrictResult{DownloadURL: "http://cdn/film.mkv"}, nil
}
func (a *account) DeleteTorrent(context.Context, string) error {
	a.mu.Lock()
	a.deleted++
	a.mu.Unlock()
	return nil
}
func (a *account) WasThere(*debrid.TorrentInfo, time.Time) bool { return a.had }

// Trying a release must never remove a torrent the owner already had, such
// as one in Clyde's library on the same account.
func TestTorrentsAlreadyOnTheAccountAreNeverRemoved(t *testing.T) {
	res := scrape.Result{Title: "Film", Magnet: "magnet:?xt=urn:btih:" + hashA, InfoHash: hashA}
	for _, had := range []bool{true, false} {
		want := 1
		if had {
			want = 0
		}
		a := &account{had: had, status: "downloading"}
		if _, err := tryProvider(context.Background(), a, res); err == nil {
			t.Fatal("an uncached torrent was accepted")
		}
		if a.deleted != want {
			t.Errorf("not cached, there before %v: %d removals, want %d", had, a.deleted, want)
		}
		a = &account{had: had, status: "downloaded"}
		out, err := tryProvider(context.Background(), a, res)
		if err != nil {
			t.Fatal(err)
		}
		if a.deleted != 0 {
			t.Error("the torrent about to play was removed")
		}
		remove(a, out) // it lost the race
		if a.deleted != want {
			t.Errorf("lost the race, there before %v: %d removals, want %d", had, a.deleted, want)
		}
	}
}

// A fresh link is for the release that is playing, however low the Version
// ranks it (a browser's pick is often far down).
func TestAgainFindsALowRankedRelease(t *testing.T) {
	u := &fakeUsenet{}
	for _, g := range []string{"AAA", "BBB", "CCC", "DDD", "EEE", "FFF", "GGG", "HHH", "III"} {
		u.results = append(u.results, scrape.Result{Title: "Inception.2010.1080p.BluRay.x264-" + g, SizeGB: 10, NZBURL: g})
	}
	low := "Inception.2010.720p.WEB-DL.AAC.x264-LOW"
	u.results = append(u.results, scrape.Result{Title: low, SizeGB: 2, NZBURL: "low"})
	r := New(scrape.NewTorrentio(), nil, rank.Settings{})
	r.Usenet = u
	m := Movie{IMDbID: "tt1375666", Title: "Inception", Year: 2010, Runtime: 148}
	v := rank.Version{"max_resolution": "1080p", "resolution_wanted": "<="}
	got, err := r.Again(context.Background(), m, "1080p", v, " (browser)", low)
	if err != nil || got.Release != low {
		t.Fatalf("got %+v, %v", got, err)
	}
	app, err := r.Resolve(context.Background(), m, "1080p", v)
	if err != nil || app.Release == low {
		t.Errorf("a browser's fresh link became the apps' pick: %+v, %v", app, err)
	}
}

// banned is an account that has taken every torrent down.
type banned struct {
	debrid.Provider
	asked *int
}

func (banned) Name() string { return "realdebrid" }
func (b banned) AddMagnet(context.Context, string) (*debrid.AddMagnetResult, error) {
	*b.asked++
	return nil, fmt.Errorf("Real-Debrid has %w", debrid.ErrBlocked)
}

func TestBannedTorrentsAreAskedForOnce(t *testing.T) {
	asked := 0
	r := New(scrape.NewTorrentio(), []debrid.Provider{banned{asked: &asked}}, rank.Settings{})
	r.Sources = func() []scrape.Source {
		return []scrape.Source{fixedSource{{Title: "Inception.2010.1080p.BluRay.x264-SPARKS", SizeGB: 10, InfoHash: hashA, Magnet: "magnet:?xt=urn:btih:" + hashA}}}
	}
	m := Movie{IMDbID: "tt1375666", Title: "Inception", Year: 2010, Runtime: 148}
	for range 3 {
		if _, err := r.Resolve(context.Background(), m, "v", rank.Version{"max_resolution": "1080p"}); err == nil {
			t.Fatal("a banned torrent played")
		}
	}
	if asked != 1 {
		t.Errorf("asked %d times, want once", asked)
	}
	if r.blocked.has("torbox", hashA) {
		t.Error("another account is not affected")
	}
}
