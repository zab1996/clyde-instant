package redact

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
)

func TestErrDropsTheAddressAndKeepsTheCause(t *testing.T) {
	err := Err(&url.Error{Op: "Get", URL: "https://torrentio.strem.fun/realdebrid=SECRET/stream/x.json", Err: context.DeadlineExceeded})
	if strings.Contains(err.Error(), "SECRET") {
		t.Errorf("key in error: %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cause lost: %v", err)
	}
	if other := errors.New("plain"); Err(other) != other || Err(nil) != nil {
		t.Error("other errors must pass unchanged")
	}
}

func TestLinks(t *testing.T) {
	got := Links(`https://user:pw@cdn.example/dl/SECRET/file.mkv?token=SECRET: 403 Forbidden; '/tmp/1.ts' ok`)
	want := `https://cdn.example/… 403 Forbidden; '/tmp/1.ts' ok`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
