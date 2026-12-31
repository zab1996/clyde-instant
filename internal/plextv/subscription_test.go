package plextv

import (
	"context"
	"net/http"
	"slices"
	"testing"
)

// The shapes plex.tv answers with (trimmed from real answers, 2026-12-15).
func TestSubscriptionReadsPassAndFeatures(t *testing.T) {
	c := New("m", "v", "p")
	c.HTTP = &http.Client{Transport: answers(func(r *http.Request) (int, string, error) {
		if r.Header.Get("X-Plex-Token") != "srv" {
			return 401, "", nil
		}
		switch r.URL.Path {
		case "/api/v2/user":
			return 200, `{"id":1,"subscription":{"active":true,"status":"Active","plan":"lifetime","features":["content_filter","guided-upgrade"]}}`, nil
		case "/api/v2/features":
			return 200, `[{"id":"guided-upgrade","uuid":"c9d9b7ee-fdd9-474e-b143-5039c04e9b9b"},{"id":"no-uuid","uuid":""}]`, nil
		}
		return 404, "", nil
	})}
	sub, err := c.Subscription(context.Background(), "srv")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"c9d9b7ee-fdd9-474e-b143-5039c04e9b9b", "guided-upgrade", "no-uuid", "content_filter"}
	if !sub.Active || !slices.Equal(sub.Features, want) {
		t.Fatalf("got %+v, want active with %v", sub, want)
	}
	if _, err := c.Subscription(context.Background(), "other"); err == nil {
		t.Fatal("a refused token must be an error, not 'no Plex Pass'")
	}
}

func TestSubscriptionWithoutPlexPass(t *testing.T) {
	c := New("m", "v", "p")
	c.HTTP = &http.Client{Transport: answers(func(r *http.Request) (int, string, error) {
		if r.URL.Path == "/api/v2/user" {
			return 200, `{"id":1,"subscription":{"active":false,"status":"Inactive","features":[]}}`, nil
		}
		return 200, `[]`, nil
	})}
	sub, err := c.Subscription(context.Background(), "srv")
	if err != nil || sub.Active {
		t.Fatalf("got %+v %v", sub, err)
	}
}

func TestWebhooks(t *testing.T) {
	c := New("m", "v", "p")
	c.HTTP = &http.Client{Transport: answers(func(r *http.Request) (int, string, error) {
		if r.URL.Path != "/api/v2/user/webhooks" || r.Header.Get("X-Plex-Token") != "srv" {
			return 401, "", nil
		}
		return 200, `[{"url":"http://192.0.2.1:7330/hook?api_key=k"},{"url":"file:///etc/passwd"},{"url":""}]`, nil
	})}
	got, err := c.Webhooks(context.Background(), "srv")
	if err != nil || !slices.Equal(got, []string{"http://192.0.2.1:7330/hook?api_key=k"}) {
		t.Fatalf("got %v %v", got, err)
	}
	if _, err := c.Webhooks(context.Background(), "other"); err == nil {
		t.Fatal("a refused token must be an error")
	}
}
