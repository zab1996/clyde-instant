package webui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestVersionLess(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"0.1.0-alpha.9", "v0.1.0-alpha.10", true},
		{"0.1.0-alpha.10", "v0.1.0-alpha.10", false},
		{"0.1.0-alpha.10-dev2", "v0.1.0-alpha.10", false},
		{"0.1.0-alpha.10-dev2", "v0.1.0-alpha.11", true},
		{"0.1.0-alpha.10", "v0.1.0-beta.1", true},
		{"0.1.0-alpha.10", "v0.1.0", true},
		{"0.1.0", "v0.1.0-alpha.12", false},
		{"0.1.0", "v0.2.0", true},
		{"0.10.0", "v0.9.0", false},
	} {
		if got := versionLess(c.a, c.b); got != c.want {
			t.Errorf("%s < %s = %v", c.a, c.b, got)
		}
	}
}

func TestFetchReleasesNewestPublishedFirst(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"tag_name":"v0.0.2","draft":true,"published_at":"2026-12-20T00:00:00Z"},
			{"tag_name":"v0.1.0-alpha.38","html_url":"u38","published_at":"2026-12-16T00:00:00Z"},
			{"tag_name":"v0.0.1","html_url":"u1","body":"notes","published_at":"2026-12-17T00:00:00Z"}]`))
	}))
	defer srv.Close()
	list, err := fetchReleases(context.Background(), srv.Client(), srv.URL)
	if err != nil || len(list) != 2 || list[0].Tag != "v0.0.1" || list[0].Body != "notes" || list[1].Tag != "v0.1.0-alpha.38" {
		t.Fatalf("%+v %v", list, err)
	}
}

// Versions were renumbered (0.1.0-alpha.38, then 0.0.1): newer means
// published later, not a higher number.
func TestNewerThanAfterRenumbering(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	list := []Release{{Tag: "v0.0.2", Published: day(20)}, {Tag: "v0.0.1", Published: day(17)}, {Tag: "v0.1.0-alpha.38", Published: day(16)}}
	for _, c := range []struct {
		cur  string
		want bool
	}{
		{"0.1.0-alpha.38", true}, // older by date, though a higher number
		{"0.0.1", true},
		{"0.0.1-dev2", true},
		{"0.0.2", false},
		{"0.0.3-dev1", false}, // a local build past the list
		{"0.0.1-alpha.1", true},
	} {
		rel, got := newerThan(c.cur, list)
		if got != c.want || (got && rel.Tag != "v0.0.2") {
			t.Errorf("%s: newer=%v (%s), want %v", c.cur, got, rel.Tag, c.want)
		}
	}
	if _, ok := newerThan("0.0.1", nil); ok {
		t.Error("newer with no releases")
	}
}

func TestMarkdownNotes(t *testing.T) {
	got := string(markdown("**Headline.** Intro\n\n### Fixed <b>\n- **Bold:** `code` and [link](https://x.y/z)\n  wrapped\n- second\n\n1. one\n<script>alert(1)</script> [bad](javascript:alert(1))"))
	for _, want := range []string{
		"<p><strong>Headline.</strong> Intro</p>",
		"<h4>Fixed &lt;b&gt;</h4>",
		`<li><strong>Bold:</strong> <code>code</code> and <a href="https://x.y/z" target="_blank" rel="noopener">link</a> wrapped</li>`,
		"<li>second</li>\n</ul>",
		"<ol>\n<li>one &lt;script&gt;alert(1)&lt;/script&gt; [bad](javascript:alert(1))</li>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "<script") || strings.Contains(got, `href="javascript`) {
		t.Errorf("unsafe output:\n%s", got)
	}
}

// redirect sends every request to a test server, whatever its host.
type redirect struct{ to string }

func (r redirect) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host = "http", strings.TrimPrefix(r.to, "http://")
	return http.DefaultTransport.RoundTrip(req)
}

func TestReleasesPage(t *testing.T) {
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"tag_name":"v0.0.2","html_url":"u2","body":"### New\n- **Faster** starts","published_at":"2026-12-20T00:00:00Z"},
			{"tag_name":"v0.0.1","html_url":"u1","body":"First","published_at":"2026-12-17T00:00:00Z"}]`))
	}))
	defer gh.Close()
	old := AppVersion
	AppVersion = "0.0.1"
	defer func() { AppVersion = old }()
	s, _, h, cookie := newTest(t)
	s.CheckUpdates, s.HTTP = true, &http.Client{Transport: redirect{gh.URL}}

	req := httptest.NewRequest("GET", "/instant/releases", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, want := range []string{`href="/instant/releases">Release notes</a>`, "<h2>v0.0.2</h2>", "newer",
		"<li><strong>Faster</strong> starts</li>", "<h2>v0.0.1</h2>", "this version", "Update: v0.0.2", "17 Dec 2026"} {
		if !strings.Contains(body, want) {
			t.Errorf("releases page lacks %q:\n%s", want, body)
		}
	}

	s.CheckUpdates = false
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "Release checks are off") {
		t.Errorf("checks off: %s", rec.Body.String())
	}
}
