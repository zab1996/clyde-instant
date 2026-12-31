package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/plextv"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A failed read is tried again within a minute for any event, not only when
// the next play starts, and addresses known before still count.
func TestWebhooksAfterAFailedRead(t *testing.T) {
	status, asked := 500, 0
	tv := plextv.New("m", "v", "p")
	tv.HTTP = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		asked++
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`[{"url":"http://192.0.2.1/h"}]`))}, nil
	})}
	o := &owner{tv: tv, st: &state{ServerToken: "srv"}}
	ctx := context.Background()
	if _, err := o.webhooks(ctx, true); err == nil {
		t.Fatal("no error")
	}
	if _, _ = o.webhooks(ctx, false); asked != 1 {
		t.Fatalf("asked %d times at once", asked)
	}
	status = 200
	later := func(d time.Duration) { o.hooksAt = o.hooksAt.Add(-d) }
	later(webhooksFresh)
	if got, err := o.webhooks(ctx, false); err != nil || len(got) != 1 {
		t.Fatalf("a minute later: %v %v", got, err)
	}
	status = 500
	later(webhooksKnown)
	if got, _ := o.webhooks(ctx, false); len(got) != 1 {
		t.Fatalf("known addresses forgotten: %v", got)
	}
}

// The web UI shows display names; the username is kept beside them.
func TestAccountUsernames(t *testing.T) {
	tv := plextv.New("m", "v", "p")
	tv.HTTP = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(
			`{"users":[{"id":1,"title":"Mash","username":"mash2k3"},{"id":2,"title":"Kid","username":null}]}`))}, nil
	})}
	o := &owner{tv: tv, st: &state{ServerToken: "srv", OwnerID: 1, OwnerUsername: "mash2k3"}}
	if a := o.account(context.Background(), 1); a.Name != "Mash" || a.Username != "mash2k3" || !a.Owner {
		t.Errorf("owner: %+v", a)
	}
	if a := o.account(context.Background(), 2); a.Name != "Kid" || a.Username != "" || a.Owner {
		t.Errorf("managed user: %+v", a)
	}
}
