package newznab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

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

// An indexer that reports its usage in apilimits teaches Clyde Instant its
// limit, and is paused once it says the limit is used up.
func TestAPILimitsAreLearned(t *testing.T) {
	used := 98
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		used++
		fmt.Fprintf(w, `<?xml version="1.0"?><rss xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/"><channel>
<newznab:apilimits apiCurrent="%d" apiMax="100" grabCurrent="0" grabMax="50"/></channel></rss>`, used)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	ix := config.Indexer{ID: "l", Name: "LimitTest", URL: srv.URL, APIKey: "k", Enabled: true}
	svc := budget.Default.Register(ServiceName(ix), budget.Rule{}, u.Hostname())
	old := client
	client = &http.Client{Transport: budget.Default.Wrap(http.DefaultTransport)}
	defer func() { client = old }()

	if _, err := Movie(context.Background(), ix, "tt1"); err != nil { // reports 99/100
		t.Fatal(err)
	}
	if _, err := Movie(context.Background(), ix, "tt1"); err != nil { // reports 100/100: paused
		t.Fatal(err)
	}
	if _, err := Movie(context.Background(), ix, "tt1"); !errors.Is(err, budget.ErrLimited) {
		t.Fatalf("third search: got %v, want ErrLimited", err)
	}
	if calls != 2 {
		t.Fatalf("indexer asked %d times, want 2", calls)
	}
	var st budget.Stat
	for _, s := range budget.Default.Stats() {
		if s.Name == svc.Name {
			st = s
		}
	}
	if st.Daily != 100 || st.Today < 100 {
		t.Fatalf("stat %+v, want limit 100 learned and 100 used", st)
	}
}

// DrunkenSlug says what was used, not how much there is.
func TestUsageWithoutALimit(t *testing.T) {
	used, limit, _, ok := apiLimits([]byte(`<rss xmlns:newznab="http://www.newznab.com/DTD/2010/feeds/attributes/"><channel><newznab:apilimits apiCurrent="35" grabCurrent="2"/></channel></rss>`))
	if !ok || used != 35 || limit != 0 {
		t.Fatalf("read %d of %d, %v", used, limit, ok)
	}
	s := budget.NewRegistry().Register("x", budget.Rule{Daily: 36})
	s.Report(used, limit, time.Time{})
	if err := s.Take(context.Background()); err != nil {
		t.Errorf("one hit is left: %v", err)
	}
	if err := s.Take(context.Background()); err == nil {
		t.Error("the limit set in Settings must count what was used elsewhere")
	}
}
