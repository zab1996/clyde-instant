package resolve

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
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

// checked is TorBox: it can say what it has, after a while.
type checked struct {
	*account
	has   map[string]bool
	amu   sync.Mutex
	asked [][]string
}

func (c *checked) CheckInstantAvailabilityBulk(_ context.Context, hashes []string) (map[string]bool, error) {
	c.amu.Lock()
	c.asked = append(c.asked, hashes)
	c.amu.Unlock()
	time.Sleep(2 * time.Second)
	out := map[string]bool{}
	for _, h := range hashes {
		out[h] = c.has[h]
	}
	return out, nil
}

// The cache check holds up only the account that needs it.
func TestOthersDoNotWaitForTheCacheCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var added []string
		tb := &checked{account: &account{status: "downloaded"}}
		r := New(scrape.NewTorrentio(), []debrid.Provider{tb, holds{mu: &mu, added: &added}}, rank.Settings{})
		r.Sources = func() []scrape.Source {
			return []scrape.Source{slow{name: "Zilean_1", rs: releases("Zilean_1", "1080p.BluRay", 4)}}
		}
		start := time.Now()
		got, err := r.Resolve(context.Background(), inception, "v", rank.Version{"max_resolution": "1080p"})
		if err != nil || got.Provider != "realdebrid" {
			t.Fatalf("%+v, %v", got, err)
		}
		if took := time.Since(start); took != 0 {
			t.Errorf("waited %v for TorBox's cache check", took)
		}
		time.Sleep(time.Minute)
		tb.amu.Lock()
		defer tb.amu.Unlock()
		if len(tb.asked) != 1 || len(tb.asked[0]) != 4 {
			t.Errorf("TorBox asked %v, want once for all four", tb.asked)
		}
	})
}

func TestCacheCheckStillDecidesForItsAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rs := releases("Zilean_1", "1080p.BluRay", 3)
		tb := &checked{account: &account{status: "downloaded"}, has: map[string]bool{rs[1].InfoHash: true}}
		r := New(scrape.NewTorrentio(), []debrid.Provider{tb}, rank.Settings{})
		r.Sources = func() []scrape.Source { return []scrape.Source{slow{name: "Zilean_1", rs: rs}} }
		got, err := r.Resolve(context.Background(), inception, "v", rank.Version{"max_resolution": "1080p"})
		if err != nil || got.Release != rs[1].Title {
			t.Fatalf("%+v, %v; want the one TorBox has", got, err)
		}
		if a := r.Records()[0].Attempts; len(a) != 2 || a[0].Result != errNotCached.Error() {
			t.Errorf("attempts: %+v", a)
		}
	})
}

// A .torrent link is waited for only when its own release is tried.
func TestSlowTorrentLinksDoNotHoldUpTheRest(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Header().Set("Location", "magnet:?xt=urn:btih:"+hashA)
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	best := scrape.Result{Title: "Inception.2010.1080p.BluRay.x264-AAA", SizeGB: 20, Source: "Zilean_1", InfoHash: strings.Repeat("b", 40), Magnet: "magnet:best"}
	link := scrape.Result{Title: "Inception.2010.720p.WEB-DL.x264-BBB", SizeGB: 2, Source: "Jackett_1", TorrentURL: srv.URL + "/x.torrent"}
	resolve := func(has string) (*Resolution, error) {
		var mu sync.Mutex
		var added []string
		r := New(scrape.NewTorrentio(), []debrid.Provider{holds{has: has, mu: &mu, added: &added}}, rank.Settings{})
		r.Sources = func() []scrape.Source { return []scrape.Source{fixedSource{link, best}} }
		return r.Resolve(context.Background(), inception, "v", rank.Version{"max_resolution": "1080p"})
	}
	if got, err := resolve("best"); err != nil || got.Release != best.Title {
		t.Fatalf("%+v, %v", got, err) // would hang here if it waited
	}
	close(release)
	if got, err := resolve(hashA); err != nil || got.Release != link.Title {
		t.Errorf("the linked one: %+v, %v", got, err)
	}
}

// slowAccount is ready after wait, counting its calls.
type slowAccount struct {
	debrid.Provider
	name string
	wait time.Duration

	mu    sync.Mutex
	calls []string
}

func (a *slowAccount) Name() string { return a.name }
func (a *slowAccount) log(call string) {
	a.mu.Lock()
	a.calls = append(a.calls, call)
	a.mu.Unlock()
}
func (a *slowAccount) made() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Join(a.calls, ",")
}
func (a *slowAccount) AddMagnet(context.Context, string) (*debrid.AddMagnetResult, error) {
	a.log("add")
	return &debrid.AddMagnetResult{ID: "1"}, nil
}
func (a *slowAccount) GetTorrentInfo(ctx context.Context, _ string) (*debrid.TorrentInfo, error) {
	a.log("info")
	select {
	case <-time.After(a.wait):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &debrid.TorrentInfo{Status: "downloaded", Links: []string{"l"}, Files: []debrid.File{{ID: 1, Path: "f.mkv", Bytes: 1}}}, nil
}
func (a *slowAccount) SelectFiles(context.Context, string, string) error { a.log("select"); return nil }
func (a *slowAccount) UnrestrictLink(context.Context, string) (*debrid.UnrestrictResult, error) {
	a.log("link")
	return &debrid.UnrestrictResult{DownloadURL: "http://cdn/f"}, nil
}
func (a *slowAccount) DeleteTorrent(context.Context, string) error { a.log("delete"); return nil }

type autoAccount struct{ *slowAccount }

func (autoAccount) AutoSelectsFiles() {}

// Once one account is ready the other stops at once and removes its torrent;
// an account that makes every file available is not asked to pick one.
func TestTheSlowerAccountStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fast := autoAccount{&slowAccount{name: "torbox", wait: time.Second}}
		slow := &slowAccount{name: "realdebrid", wait: time.Minute}
		res := scrape.Result{Title: "x", Magnet: "magnet:x", InfoHash: hashA}
		out, _ := race(context.Background(), []debrid.Provider{fast, slow}, nil, res)
		if out == nil || out.Provider != "torbox" {
			t.Fatalf("%+v", out)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if got := fast.made(); got != "add,info,link" {
			t.Errorf("the account that won made %s", got)
		}
		if got := slow.made(); got != "add,info,delete" {
			t.Errorf("the slower account made %s, want add,info,delete", got)
		}
	})
}
