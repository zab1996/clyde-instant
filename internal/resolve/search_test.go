package resolve

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zab1996/clyde-instant/internal/debrid"
	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/scrape"
)

// slow is a scraper that answers after a while.
type slow struct {
	name  string
	after time.Duration
	rs    []scrape.Result
	err   error
	asked *int
}

func (s slow) Name() string { return s.name }
func (s slow) Search(context.Context, scrape.Query) ([]scrape.Result, error) {
	if s.asked != nil {
		*s.asked++
	}
	time.Sleep(s.after)
	return s.rs, s.err
}

// holds is an account that has only the torrents named.
type holds struct {
	debrid.Provider
	has string // part of the magnet, "" for everything

	mu    *sync.Mutex
	added *[]string
}

func (holds) Name() string { return "realdebrid" }
func (h holds) AddMagnet(_ context.Context, magnet string) (*debrid.AddMagnetResult, error) {
	h.mu.Lock()
	*h.added = append(*h.added, magnet)
	h.mu.Unlock()
	if !strings.Contains(magnet, h.has) {
		return nil, errors.New("not cached")
	}
	return &debrid.AddMagnetResult{ID: magnet}, nil
}
func (holds) GetTorrentInfo(_ context.Context, id string) (*debrid.TorrentInfo, error) {
	return &debrid.TorrentInfo{ID: id, Status: "downloaded", Links: []string{"l"}, Files: []debrid.File{{ID: 1, Path: "f.mkv", Bytes: 1 << 30}}}, nil
}
func (holds) SelectFiles(context.Context, string, string) error { return nil }
func (holds) DeleteTorrent(context.Context, string) error       { return nil }
func (holds) UnrestrictLink(context.Context, string) (*debrid.UnrestrictResult, error) {
	return &debrid.UnrestrictResult{DownloadURL: "http://cdn/f.mkv"}, nil
}

// releases makes n releases of Inception from a scraper.
func releases(scraper, quality string, n int) []scrape.Result {
	var out []scrape.Result
	for i := range n {
		h := fmt.Sprintf("%039d%x", len(scraper)*100+i, len(quality)%16)
		out = append(out, scrape.Result{Title: fmt.Sprintf("Inception.2010.%s.x264-%s%d", quality, strings.ToUpper(scraper[:3]), i),
			SizeGB: 10, Source: scraper, InfoHash: h, Magnet: "magnet:" + scraper + h})
	}
	return out
}

var inception = Movie{IMDbID: "tt1375666", Title: "Inception", Year: 2010, Runtime: 148}

func TestSlowScrapersAreNotWaitedFor(t *testing.T) {
	plain := rank.Version{"max_resolution": "1080p", "resolution_wanted": "<="}
	prefers := rank.Version{"max_resolution": "1080p", "resolution_wanted": "<=", "enable_scraper_priorities": true, "Jackett_1": 500.0}
	for _, tc := range []struct {
		what       string
		v          rank.Version
		quick      int    // releases the quick scraper finds
		has        string // what the account has
		usenet     time.Duration
		wantTook   time.Duration
		wantSource string
		wantLate   bool
	}{
		{"enough found", plain, 3, "", 0, patience, "Zilean_1", true},
		{"too few found", plain, 2, "", 0, 20 * time.Second, "", false},
		{"the slow one has priority", prefers, 5, "", 0, 20 * time.Second, "Jackett_1", false},
		{"only the slow one's plays", plain, 4, "Jackett", 0, 20 * time.Second, "Jackett_1", false},
		{"usenet is waited for", plain, 4, "", 8 * time.Second, 8 * time.Second, "", true},
		{"a slow indexer is not", plain, 4, "", 15 * time.Second, usenetPatience, "Zilean_1", true},
	} {
		t.Run(tc.what, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var mu sync.Mutex
				var added []string
				r := New(scrape.NewTorrentio(), []debrid.Provider{holds{has: tc.has, mu: &mu, added: &added}}, rank.Settings{})
				r.Sources = func() []scrape.Source {
					return []scrape.Source{
						slow{name: "Zilean_1", after: 100 * time.Millisecond, rs: releases("Zilean_1", "1080p.BluRay", tc.quick)},
						slow{name: "Jackett_1", after: 20 * time.Second, rs: releases("Jackett_1", "1080p.WEB-DL", 3)},
					}
				}
				if tc.usenet > 0 {
					r.Usenet = lateUsenet{&fakeUsenet{}, tc.usenet}
				}
				start := time.Now()
				got, err := r.Resolve(context.Background(), inception, "v", tc.v)
				if err != nil {
					t.Fatal(err)
				}
				if took := time.Since(start); took != tc.wantTook {
					t.Errorf("took %v, want %v", took, tc.wantTook)
				}
				if tc.wantSource != "" && !strings.Contains(got.TorrentID, tc.wantSource) {
					t.Errorf("played %s, want one of %s", got.TorrentID, tc.wantSource)
				}
				if late := r.Records()[0].Late; (len(late) > 0) != tc.wantLate {
					t.Errorf("record says too slow: %v", late)
				}
				seen := map[string]bool{}
				for _, m := range added {
					if seen[m] {
						t.Errorf("%s was tried twice", m)
					}
					seen[m] = true
				}
				// What came late is there for the next time, without asking again.
				f, _ := r.searchFor(inception).all(context.Background())
				if len(f.torrents) != tc.quick+3 {
					t.Errorf("%d torrents kept, want %d", len(f.torrents), tc.quick+3)
				}
			})
		})
	}
}

type lateUsenet struct {
	*fakeUsenet
	after time.Duration
}

func (l lateUsenet) Search(ctx context.Context, m Movie, found func([]scrape.Result)) error {
	time.Sleep(l.after)
	return l.fakeUsenet.Search(ctx, m, found)
}

// Two people opening one title make one search, and a viewer who leaves does
// not end it for the other.
func TestViewersShareASearch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asked := 0
		var mu sync.Mutex
		var added []string
		r := New(scrape.NewTorrentio(), []debrid.Provider{holds{mu: &mu, added: &added}}, rank.Settings{})
		r.Sources = func() []scrape.Source {
			return []scrape.Source{slow{name: "Zilean_1", after: 2 * time.Second, rs: releases("Zilean_1", "1080p.BluRay", 1), asked: &asked}}
		}
		v := rank.Version{"max_resolution": "1080p"}
		gone, leave := context.WithTimeout(context.Background(), time.Second)
		defer leave()
		var wg sync.WaitGroup
		wg.Go(func() {
			if _, err := r.Resolve(gone, inception, "a", v); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("the one who left got %v", err)
			}
		})
		wg.Go(func() {
			time.Sleep(500 * time.Millisecond)
			if _, err := r.Resolve(context.Background(), inception, "b", v); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if asked != 1 {
			t.Errorf("searched %d times, want once", asked)
		}
	})
}

func TestEverySourceFailingIsAnError(t *testing.T) {
	var mu sync.Mutex
	var added []string
	r := New(scrape.NewTorrentio(), []debrid.Provider{holds{mu: &mu, added: &added}}, rank.Settings{})
	r.Sources = func() []scrape.Source { return []scrape.Source{slow{name: "Jackett_1", err: errors.New("HTTP 502")}} }
	if _, err := r.Resolve(context.Background(), inception, "v", rank.Version{}); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Errorf("got %v", err)
	}
	if r.searchFor(inception).fresh(time.Now().Add(failedTTL)) {
		t.Error("a failed search must be made again soon")
	}
}
