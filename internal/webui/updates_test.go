package webui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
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

func TestLatestRelease(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"tag_name":"v0.1.0-alpha.12","html_url":"u12","draft":true},
			{"tag_name":"v0.1.0-alpha.11","html_url":"u11"},{"tag_name":"v0.1.0-alpha.10","html_url":"u10"}]`))
	}))
	defer srv.Close()
	rel, err := latestRelease(context.Background(), srv.Client(), srv.URL)
	if err != nil || rel.Tag != "v0.1.0-alpha.11" || rel.URL != "u11" {
		t.Errorf("%+v %v", rel, err)
	}
}
