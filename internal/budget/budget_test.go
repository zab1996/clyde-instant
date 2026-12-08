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
