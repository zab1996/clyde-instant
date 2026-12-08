package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/resolve"
)

func testApp(t *testing.T) *onDemand {
	t.Helper()
	dir := t.TempDir()
	store, err := config.Open(filepath.Join(dir, "config.json"), func() config.Config { return config.Defaults(dir) })
	if err != nil {
		t.Fatal(err)
	}
	od, err := setupOnDemand(context.Background(), dir, store, "", catalog.New())
	if err != nil {
		t.Fatal(err)
	}
	return od
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Versions that fall back to a Version follow its new name, and lose the
// fallback when it is deleted.
func TestFallbacksFollowRenameAndDelete(t *testing.T) {
	od := testApp(t)
	must(t, od.SaveVersion("Little", rank.Version{"max_resolution": "720p"}))
	must(t, od.SaveVersion("1080p", rank.Version{"max_resolution": "1080p", "fallback_version": "Little"}))
	must(t, od.SetActiveVersion("Little"))
	must(t, od.RenameVersion("Little", "Small", rank.Version{"max_resolution": "720p"}))
	vs, active := od.Versions()
	if active != "Small" || vs["Little"] != nil || resolve.FallbackOf(vs["1080p"]) != "Small" {
		t.Fatalf("after the rename: active %s, %v", active, vs)
	}
	if err := od.RenameVersion("Small", "1080p", rank.Version{}); err == nil {
		t.Error("a rename replaced another Version")
	}
	if err := od.DeleteVersion("Small"); err == nil {
		t.Error("the active Version was deleted")
	}
	must(t, od.SetActiveVersion("1080p"))
	must(t, od.DeleteVersion("Small"))
	vs, _ = od.Versions()
	if fb := resolve.FallbackOf(vs["1080p"]); fb != "" {
		t.Errorf("still falls back to %q, which is gone", fb)
	}
}

// A title already opened gets a new pick once the Versions change, and only
// then.
func TestTitlesAreOutdatedWhenVersionsChange(t *testing.T) {
	od := testApp(t)
	m := &catalog.Movie{}
	pick := func() {
		_, _, rev := od.activeVersion()
		m.SetPick(catalog.Pick{Revision: rev})
	}
	pick()
	must(t, od.SaveVersion("Big", rank.Version{"max_resolution": "2160p"}))
	if !od.outdated(m) {
		t.Error("a new Version was saved")
	}
	pick()
	must(t, od.SaveVersion("Big", rank.Version{"max_resolution": "2160p"})) // the same
	must(t, od.SetActiveVersion(rank.DefaultVersion))                       // already active
	if od.outdated(m) {
		t.Error("nothing changed")
	}
	must(t, od.SetActiveVersion("Big"))
	if !od.outdated(m) {
		t.Error("another Version is active")
	}
}

// Both are saved as they are by the settings page; the server must start
// with them.
func TestStartsWithAnOddUsenetSetup(t *testing.T) {
	od := testApp(t)
	must(t, od.cfg.Update(func(c *config.Config) error {
		p := config.UsenetProvider{ID: "a", Name: "News", Host: "127.0.0.1", Port: 1, Connections: 1, Enabled: true, Backfill: true}
		q := p
		q.ID = "b"
		c.Usenet = []config.UsenetProvider{p, q}
		return nil
	}))
	u, err := newUsenetSource(context.Background(), od.cfg)
	must(t, err)
	defer u.pool.Close()
	if !u.pool.Ready() {
		t.Error("no Usenet pool")
	}
}

func TestListenerMovesWithoutDroppingTheOldOneOnFailure(t *testing.T) {
	l := &listener{handler: http.NotFoundHandler()}
	must(t, l.Serve("127.0.0.1:0"))
	defer l.Close()
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer taken.Close()
	if err := l.Serve(taken.Addr().String()); err == nil {
		t.Fatal("listening on a taken address")
	}
	if l.addr != "127.0.0.1:0" {
		t.Errorf("moved to %s although it failed", l.addr)
	}
}

func TestNewInstallHasWorkingVersions(t *testing.T) {
	od := testApp(t)
	vs, active := od.Versions()
	if active != rank.DefaultVersion || vs["4k"] == nil {
		t.Fatalf("active %q of %d", active, len(vs))
	}
	for name, v := range vs {
		if fb := resolve.FallbackOf(v); fb != "" && vs[fb] == nil {
			t.Errorf("%s falls back to %q, which a new install lacks", name, fb)
		}
		if v.Bool("enable_scraper_priorities", true) {
			t.Errorf("%s prefers scrapers on a new install", name)
		}
	}
}

// A viewer's own Version follows a rename and ends with a delete.
func TestViewersVersionFollowsChanges(t *testing.T) {
	od := testApp(t)
	must(t, od.SaveVersion("Kids", rank.Version{"max_resolution": "720p"}))
	must(t, od.cfg.Update(func(c *config.Config) error { c.UserVersions = map[string]string{"2": "Kids", "3": "4k"}; return nil }))
	must(t, od.RenameVersion("Kids", "Children", rank.Version{"max_resolution": "720p"}))
	if got := od.cfg.Get().UserVersions; got["2"] != "Children" || got["3"] != "4k" {
		t.Errorf("after the rename: %v", got)
	}
	must(t, od.DeleteVersion("Children"))
	if got := od.cfg.Get().UserVersions; len(got) != 1 || got["3"] != "4k" {
		t.Errorf("after the delete: %v", got)
	}
}

// Pictures come from TMDB once, then from disk, also after a restart.
func TestPicturesAreKeptOnDisk(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write([]byte("jpeg"))
	}))
	defer srv.Close()
	od := testApp(t)
	od.tmdb.HTTP = &http.Client{Transport: rewrite{srv.URL}}
	m := &catalog.Movie{PosterPath: "/p.jpg"}
	for range 2 {
		if b, ctype, err := od.images(context.Background(), m, "thumb"); err != nil || string(b) != "jpeg" || ctype != "image/jpeg" {
			t.Fatalf("%q %q %v", b, ctype, err)
		}
	}
	od.imageCache.Clear() // a restart
	if _, _, err := od.images(context.Background(), m, "thumb"); err != nil || asked != 1 {
		t.Errorf("TMDB asked %d times, %v", asked, err)
	}
}

type rewrite struct{ to string }

func (r rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	u, _ := url.Parse(r.to + req.URL.Path)
	req = req.Clone(req.Context())
	req.URL, req.Host = u, u.Host
	return http.DefaultTransport.RoundTrip(req)
}
