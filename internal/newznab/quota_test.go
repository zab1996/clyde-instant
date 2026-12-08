package newznab

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/zab1996/clyde-instant/internal/budget"
	"github.com/zab1996/clyde-instant/internal/config"
)

// An indexer that answers "request limit reached" is not asked again that
// day: the next search fails at once without a request.
func TestQuotaAnswerPausesIndexer(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Write([]byte(`<?xml version="1.0"?><error code="500" description="Request limit reached"/>`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	ix := config.Indexer{ID: "q", Name: "QuotaTest", URL: srv.URL, APIKey: "k", Enabled: true}
	budget.Default.Register(ServiceName(ix), budget.Rule{}, u.Hostname())
	old := client
	client = &http.Client{Transport: budget.Default.Wrap(http.DefaultTransport)}
	defer func() { client = old }()

	_, err := Movie(context.Background(), ix, "tt0133093")
	var ne *Error
	if !errors.As(err, &ne) || !ne.QuotaReached() {
		t.Fatalf("first search: got %v, want a quota error", err)
	}
	_, err = Movie(context.Background(), ix, "tt0133093")
	if !errors.Is(err, budget.ErrLimited) {
		t.Fatalf("second search: got %v, want ErrLimited", err)
	}
	if calls != 1 {
		t.Fatalf("indexer asked %d times, want 1", calls)
	}
}
