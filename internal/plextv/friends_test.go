package plextv

import "testing"

func TestParseAccessTokens(t *testing.T) {
	body := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<tokens>
  <token token="owner-device" owned="1" username="owner" id="42"/>
  <token token="friend-a" owned="0" type="server">
    <invited id="100" username="alice" title="Alice"/>
    <settings filterMovies="contentRating&lt;=PG-13" filterTelevision="contentRating!=TV-MA" allowSync="0"/>
  </token>
  <token token="friend-b" owned="0" username="bob" id="101"/>
  <token token="gone" owned="0" tokenDisabled="1" id="102"/>
  <token token="nobody" owned="0"/>
</tokens>`)
	got, err := parseAccessTokens(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	a := got[0]
	if a.ID != 100 || a.Name != "Alice" || a.Token != "friend-a" || a.FilterMovies != "contentRating<=PG-13" || a.FilterTV != "contentRating!=TV-MA" {
		t.Errorf("alice %+v", a)
	}
	if b := got[1]; b.ID != 101 || b.Name != "bob" || b.FilterMovies != "" {
		t.Errorf("bob %+v", b)
	}
}
