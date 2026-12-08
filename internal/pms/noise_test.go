package pms

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestExpectedRequestsAreNotWarnings(t *testing.T) {
	var out bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	defer slog.SetDefault(old)
	h := testServer().Handler()
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	photo := func(u string) *httptest.ResponseRecorder {
		return get("/photo/:/transcode?width=60&url=" + url.QueryEscape(u))
	}
	if rec := get("/:/websockets/notifications"); rec.Code != 404 {
		t.Errorf("notifications: %d", rec.Code)
	}
	avatar := "https://plex.tv/users/0a1b2c/avatar?c=123&size=60"
	if rec := photo(avatar); rec.Code != 302 || rec.Header().Get("Location") != avatar {
		t.Errorf("avatar: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if out.Len() > 0 {
		t.Errorf("logged: %s", out.String())
	}
	for _, u := range []string{"https://evil.example/users/a/avatar", "https://plex.tv.evil.example/users/a/avatar", "https://plex.tv/users/a/avatar/../../x", "https://plex.tv@evil.example/users/a/avatar"} {
		if rec := photo(u); rec.Code != 404 {
			t.Errorf("%s: %d, want 404", u, rec.Code)
		}
	}
	get("/no/such/page")
	if !strings.Contains(out.String(), "/no/such/page") {
		t.Error("other failures should still be logged")
	}
}
