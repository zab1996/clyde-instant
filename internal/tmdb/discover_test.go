package tmdb

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// "Newest" must start at titles that are out and that someone has seen:
// TMDB's newest are next year's films and festival titles with no votes,
// which the library hides, leaving the row empty.
func TestNewestStartsAtWhatIsOut(t *testing.T) {
	q := Discover{Genre: 99, Sort: "newest", Until: "2026-12-10"}.Values()
	if got := q.Get("primary_release_date.lte"); got != "2026-12-10" {
		t.Errorf("primary_release_date.lte = %q", got)
	}
	if got := q.Get("vote_count.gte"); got != "30" {
		t.Errorf("vote_count.gte = %q", got)
	}
	tv := Discover{TV: true, Sort: "newest", Until: "2026-12-10", YearTo: 2020}.Values()
	if got := tv.Get("first_air_date.lte"); got != "2020-12-31" {
		t.Errorf("an earlier year limit must win, got %q", got)
	}
	if got := (Discover{Sort: "newest", MinVotes: 5}).Values().Get("vote_count.gte"); got != "5" {
		t.Errorf("a row's own minimum must win, got %q", got)
	}
}

func TestLanguageAndCountry(t *testing.T) {
	q := Discover{Language: "ko", Country: "KR"}.Values()
	if q.Get("with_original_language") != "ko" || q.Get("with_origin_country") != "KR" {
		t.Errorf("query = %v", q)
	}
	if q := (Discover{}).Values(); q.Has("with_original_language") || q.Has("with_origin_country") {
		t.Errorf("any language or country should ask for none: %v", q)
	}
}

type respond func(*http.Request) string

func (f respond) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(f(r))), Request: r}, nil
}

func TestLanguageAndCountryNames(t *testing.T) {
	c := New("k")
	c.HTTP = &http.Client{Transport: respond(func(r *http.Request) string {
		if strings.HasSuffix(r.URL.Path, "/languages") {
			return `[{"iso_639_1":"xx","english_name":"No Language"},{"iso_639_1":"ko","english_name":"Korean"},{"iso_639_1":"fr","english_name":"French"}]`
		}
		return `[{"iso_3166_1":"KR","english_name":"South Korea"}]`
	})}
	langs, err := c.Languages(t.Context())
	if err != nil || len(langs) != 2 || langs[0].Name != "French" || langs[1].Code != "ko" {
		t.Errorf("languages = %v, %v", langs, err)
	}
	countries, err := c.Countries(t.Context())
	if err != nil || len(countries) != 1 || countries[0].Code != "KR" {
		t.Errorf("countries = %v, %v", countries, err)
	}
}
