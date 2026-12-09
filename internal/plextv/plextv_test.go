package plextv

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Shape of a claim/exchange reply: the account token is an attribute, the
// server token a child element. Values are made up.
const claimReply = `<?xml version="1.0" encoding="UTF-8"?>
<user email="owner@example.com" id="881054264" username="owner" authenticationToken="ACCOUNTTOKEN">
  <subscription active="0" status="Inactive" plan=""/>
  <authentication-token>SERVERTOKEN</authentication-token>
</user>`

func TestClaimKeepsServerTokenNotAccountToken(t *testing.T) {
	o, err := parseClaimResponse([]byte(claimReply))
	if err != nil {
		t.Fatal(err)
	}
	if o.Token != "SERVERTOKEN" {
		t.Errorf("token = %q, want the <authentication-token> element", o.Token)
	}
	if o.ID != 881054264 || o.Username != "owner" {
		t.Errorf("owner = %+v", o)
	}
}

func TestClaimWithoutServerTokenFails(t *testing.T) {
	if _, err := parseClaimResponse([]byte(`<user id="1" authenticationToken="ACCOUNTTOKEN"/>`)); err == nil {
		t.Error("an account-token-only reply must not be accepted as a claim")
	}
}

type answers func(*http.Request) (int, string, error)

func (f answers) RoundTrip(r *http.Request) (*http.Response, error) {
	code, body, err := f(r)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// An outage of plex.tv must not stop someone who is already watching, and
// must not let anyone new in.
func TestKnownTokensOutliveAnOutage(t *testing.T) {
	down := false
	c := New("m", "v", "p")
	c.HTTP = &http.Client{Transport: answers(func(r *http.Request) (int, string, error) {
		if down {
			return 0, "", errors.New("connection refused")
		}
		if r.Header.Get("X-Plex-Token") == "bad" {
			return 401, "", nil
		}
		return 200, `{"id":7}`, nil
	})}
	ctx := context.Background()
	if id, err := c.UserID(ctx, "good"); id != 7 || err != nil {
		t.Fatalf("good token: %d %v", id, err)
	}
	if id, err := c.UserID(ctx, "bad"); id != 0 || err != nil {
		t.Fatalf("bad token: %d %v", id, err)
	}
	down = true
	for tok, tc := range c.tokens {
		tc.checked = tc.checked.Add(-2 * tokenTTL)
		c.tokens[tok] = tc
	}
	if id, err := c.UserID(ctx, "good"); id != 7 || err != nil {
		t.Errorf("known token during an outage: %d %v", id, err)
	}
	for _, tok := range []string{"bad", "new"} {
		if id, err := c.UserID(ctx, tok); id != 0 || err == nil {
			t.Errorf("%s token during an outage: %d %v, want an error", tok, id, err)
		}
	}
	c.tokens["good"] = tokenCheck{userID: 7, checked: time.Now().Add(-2 * staleTTL)}
	if id, err := c.UserID(ctx, "good"); id != 0 || err == nil {
		t.Errorf("token last seen days ago: %d %v, want an error", id, err)
	}
}

// Manage Library Access offers only the libraries a server registered: they
// go to servers.xml as Directory siblings of the Server, as PMS writes them.
func TestRegisterServerSendsTheLibraries(t *testing.T) {
	var body string
	c := New("mid", "1.0", "p")
	c.HTTP = &http.Client{Transport: answers(func(r *http.Request) (int, string, error) {
		raw, _ := io.ReadAll(r.Body)
		body = string(raw)
		return 201, "", nil
	})}
	c.Sections = func() []Section {
		return []Section{{1, "movie", "Movies", "u1"}, {2, "show", "TV & Shows", "u2"}}
	}
	if err := c.RegisterServer(context.Background(), "tok", "Clyde Instant", 32400); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<MediaContainer size="3">`, `machineIdentifier="mid"`, `</Server><Directory key="1" type="movie" title="Movies" uuid="u1"`,
		`<Directory key="2" type="show" title="TV &amp; Shows" uuid="u2"`} {
		if !strings.Contains(body, want) {
			t.Errorf("registration lacks %s:\n%s", want, body)
		}
	}
}
