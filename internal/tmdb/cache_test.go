package tmdb

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

type fakeTransport struct {
	calls int
	err   error
}

func (f *fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	rec := &http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody, Request: r}
	rec.Body = readCloser{strings.NewReader(`{"id":603,"title":"The Matrix","imdb_id":"tt0133093"}`)}
	return rec, nil
}

type readCloser struct{ *strings.Reader }

func (readCloser) Close() error { return nil }

// A restart (a new client on the same folder) does not look a title up again.
func TestDetailsAreKeptOnDisk(t *testing.T) {
	dir := t.TempDir()
	tr := &fakeTransport{}
	for range 2 {
		c := New("KEY")
		c.HTTP = &http.Client{Transport: tr}
		if err := c.SetCacheDir(dir); err != nil {
			t.Fatal(err)
		}
		m, err := c.Movie(context.Background(), 603)
		if err != nil || m.Title != "The Matrix" {
			t.Fatalf("%+v %v", m, err)
		}
	}
	if tr.calls != 1 {
		t.Fatalf("asked TMDB %d times, want 1", tr.calls)
	}
}

func TestErrorsDoNotQuoteTheKey(t *testing.T) {
	c := New("SECRETKEY")
	c.HTTP = &http.Client{Transport: &fakeTransport{err: errors.New("context canceled")}}
	_, err := c.Movie(context.Background(), 603)
	if err == nil || strings.Contains(err.Error(), "SECRETKEY") {
		t.Fatalf("error %v must not hold the key", err)
	}
}
