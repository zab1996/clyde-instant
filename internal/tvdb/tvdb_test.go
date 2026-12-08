package tvdb

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAirs(t *testing.T) {
	logins, lookups := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login":
			logins++
			fmt.Fprintf(w, `{"data":{"token":"t%d"}}`, logins)
		case r.Header.Get("Authorization") == "Bearer t1" && logins == 1 && lookups == 1:
			lookups++
			w.WriteHeader(http.StatusUnauthorized) // the first token ran out
		case strings.HasPrefix(r.URL.Path, "/series/81189/"):
			lookups++
			w.Write([]byte(`{"data":{"airsTime":"21:00","originalCountry":"usa","originalNetwork":{"country":"usa"}}}`))
		case strings.HasPrefix(r.URL.Path, "/series/2/"):
			lookups++
			w.Write([]byte(`{"data":{"airsTime":"9:30 PM","originalCountry":"gbr"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := New(func() string { return "k" })
	c.URL = srv.URL
	ctx := context.Background()
	bb := c.Airs(ctx, 81189)
	at, ok := bb.At("2026-12-06")
	if !ok || !at.Equal(time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC)) {
		t.Fatalf("Breaking Bad airs %v (%v), want 21:00 New York", at, ok)
	}
	if c.Airs(ctx, 81189).Clock != "21:00" || lookups != 1 {
		t.Errorf("asked %d times; the answer is kept", lookups)
	}
	uk := c.Airs(ctx, 2) // the token is refused once: signs in again
	if at, ok := uk.At("2026-07-01"); !ok || !at.Equal(time.Date(2026, 7, 1, 20, 30, 0, 0, time.UTC)) || logins != 2 {
		t.Errorf("UK show at %v (%v) after %d logins", at, ok, logins)
	}
	if a := c.Airs(ctx, 3); !a.Unknown {
		t.Errorf("an unknown series: %+v", a)
	}
	if a := New(func() string { return "" }).Airs(ctx, 81189); !a.Unknown {
		t.Error("no key: nothing to ask")
	}
}
