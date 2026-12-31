package budget

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

func TestDailyCapRefusesWithoutCalling(t *testing.T) {
	r := NewRegistry()
	s := r.Register("Indexer X", Rule{Daily: 2})
	ctx := context.Background()
	for i := range 2 {
		if err := s.Take(ctx); err != nil {
			t.Fatalf("take %d: %v", i, err)
		}
	}
	err := s.Take(ctx)
	if !errors.Is(err, ErrLimited) {
		t.Fatalf("third take: got %v, want ErrLimited", err)
	}
	if st := s.stat(); st.Today != 2 || st.Refused != 1 {
		t.Fatalf("stat = %+v", st)
	}
}

func TestRateLimitSpacesRequests(t *testing.T) {
	r := NewRegistry()
	s := r.Register("Slow", Rule{PerSecond: 20, Burst: 1})
	start := time.Now()
	for range 3 {
		if err := s.Take(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d < 90*time.Millisecond {
		t.Fatalf("3 requests at 20/s burst 1 took %v, want >= ~100ms", d)
	}
}

func TestTooLongAWaitFailsFast(t *testing.T) {
	r := NewRegistry()
	s := r.Register("Glacial", Rule{PerSecond: 0.01, Burst: 1})
	_ = s.Take(context.Background())
	start := time.Now()
	if err := s.Take(context.Background()); !errors.Is(err, ErrLimited) {
		t.Fatalf("got %v, want ErrLimited", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("should fail at once, not wait")
	}
}

func TestTransportPausesAfter429(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	r := NewRegistry()
	r.Register("Busy", Rule{}, u.Hostname())
	c := &http.Client{Transport: r.Wrap(http.DefaultTransport)}
	resp, err := c.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	_, err = c.Get(srv.URL)
	var le *LimitedError
	if !errors.As(err, &le) || le.Service != "Busy" {
		t.Fatalf("second call: got %v, want a LimitedError for Busy", err)
	}
	if calls != 1 {
		t.Fatalf("server called %d times, want 1", calls)
	}
	if until := time.Until(le.Until); until < 100*time.Second || until > 125*time.Second {
		t.Fatalf("paused for %v, want ~120s from Retry-After", until)
	}
}

func TestUnknownHostsPassThrough(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	r := NewRegistry()
	c := &http.Client{Transport: r.Wrap(http.DefaultTransport)}
	for range 50 {
		resp, err := c.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if len(r.Stats()) != 0 {
		t.Fatal("unknown hosts must not be counted")
	}
}

func TestCountsAndPausesSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.json")
	a := NewRegistry()
	a.Register("Indexer X", Rule{Daily: 10})
	_ = a.Load(path)
	s := a.Service("Indexer X")
	for range 3 {
		_ = s.Take(context.Background())
	}
	s.PauseUntilReset("limit reached")
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}

	b := NewRegistry()
	b.Register("Indexer X", Rule{Daily: 10})
	if err := b.Load(path); err != nil {
		t.Fatal(err)
	}
	st := b.Service("Indexer X").stat()
	if st.Today != 3 || st.PausedTill.IsZero() {
		t.Fatalf("after restart: %+v, want 3 today and still paused", st)
	}
}

// Indexers and scrapers are registered from the settings after the file is
// read, some only when first used: a restart must not reset their day.
func TestRestartKeepsServicesRegisteredLater(t *testing.T) {
	path := filepath.Join(t.TempDir(), "budget.json")
	a := NewRegistry()
	_ = a.Load(path)
	s := a.Register("Indexer X", Rule{})
	for range 3 {
		_ = s.Take(context.Background())
	}
	s.Report(3, 5, time.Time{})
	if err := a.Save(); err != nil {
		t.Fatal(err)
	}

	b := NewRegistry()
	if err := b.Load(path); err != nil {
		t.Fatal(err)
	}
	_ = b.Register("Other", Rule{}).Take(context.Background())
	if err := b.Save(); err != nil { // saved before X is registered again
		t.Fatal(err)
	}

	c := NewRegistry()
	if err := c.Load(path); err != nil {
		t.Fatal(err)
	}
	if st := c.Register("Indexer X", Rule{}).stat(); st.Today != 3 || st.Daily != 5 {
		t.Fatalf("after restarts: %+v, want 3 of 5 used", st)
	}
}

// Real-Debrid answers 503 for one dead file; the others still work.
func TestItemFailureDoesNotPauseTheService(t *testing.T) {
	r := NewRegistry()
	rd := r.Register("RD", Rule{BusyPerItem: true})
	rd.Overloaded("", http.StatusServiceUnavailable)
	if err := rd.Take(context.Background()); err != nil {
		t.Errorf("paused by an item's 503: %v", err)
	}
	rd.Overloaded("", http.StatusTooManyRequests)
	if err := rd.Take(context.Background()); err == nil {
		t.Error("a 429 must pause it")
	}
	rd.Resume()
	if err := rd.Take(context.Background()); err != nil {
		t.Errorf("still paused after Resume: %v", err)
	}
}

// A start that has to try several releases is not slowed down by our own
// limits, and the busiest minute stays within what the services allow.
func TestDebridStartsAreNotHeldUp(t *testing.T) {
	for name, c := range map[string]struct{ calls, perMinute int }{"Real-Debrid": {25, 250}, "TorBox": {15, 300}} {
		var rule Rule
		for _, b := range builtin {
			if b.name == name {
				rule = b.rule
			}
		}
		if rule.Burst < c.calls {
			t.Errorf("%s: five tries need %d requests, only %d go through at once", name, c.calls, rule.Burst)
		}
		if most := rule.Burst + int(60*rule.PerSecond); most > c.perMinute*9/10 {
			t.Errorf("%s: up to %d requests a minute, too close to its %d", name, most, c.perMinute)
		}
	}
}

func TestKindsNameRequestsWithoutIDsOrKeys(t *testing.T) {
	for raw, want := range map[string]string{
		"https://api.themoviedb.org/3/movie/603?api_key=SECRET":                        "GET /N/movie/N",
		"https://api.themoviedb.org/3/tv/1396/season/2":                                "GET /N/tv/N/season/N",
		"https://indexer.example/api?t=tvsearch&apikey=SECRET&season=1":                "GET /api ?t=tvsearch",
		"https://comet.example/eyJhIjoiYmFzZTY0LWNvbmZpZy13aXRoLWtleSJ9/stream/x.json": "GET /…/stream/x.json",
	} {
		req := httptest.NewRequest("GET", raw, nil)
		if got := kindOf(req); got != want {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
}

func TestDownloadsGoBeforeWaitingSearches(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	r := NewRegistry()
	r.Register("Slow", Rule{PerSecond: 5, Burst: 1, DownloadsFirst: true}, u.Host)
	c := &http.Client{Transport: r.Wrap(http.DefaultTransport)}
	order := make(chan string, 5)
	ask := func(kind string) {
		resp, err := c.Get(srv.URL + "/api?t=" + kind)
		if err != nil {
			t.Error(err)
		} else {
			resp.Body.Close()
		}
		order <- kind
	}
	ask("search")
	<-order
	for range 3 {
		go ask("search")
	}
	time.Sleep(50 * time.Millisecond)
	go ask("get")
	if got := <-order; got != "get" {
		t.Errorf("%s went first, want the download", got)
	}
	for range 3 { // and the searches still get their turn
		<-order
	}
}
