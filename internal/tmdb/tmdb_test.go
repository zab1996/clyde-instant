package tmdb

import (
	"encoding/json"
	"testing"
)

func TestAvailableFrom(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{"theatrical only: 180 days after", `{"release_date":"2026-10-19","release_dates":{"results":[{"iso_3166_1":"US","release_dates":[{"type":3,"release_date":"2026-10-21T00:00:00.000Z"}]}]}}`, "2027-04-19"},
		{"a lone digital date on the cinema date is a mistake", `{"release_dates":{"results":[{"iso_3166_1":"US","release_dates":[{"type":3,"release_date":"2026-10-21T00:00:00.000Z"},{"type":4,"release_date":"2026-10-23T00:00:00.000Z"}]}]}}`, "2027-04-19"},
		{"premiere only: two years after", `{"release_dates":{"results":[{"iso_3166_1":"FR","release_dates":[{"type":1,"release_date":"2025-05-20T00:00:00.000Z"}]}]}}`, "2027-05-20"},
		{"earliest digital or physical, any country", `{"release_date":"2026-07-15","release_dates":{"results":[
			{"iso_3166_1":"US","release_dates":[{"type":3,"release_date":"2026-07-15T00:00:00.000Z"},{"type":5,"release_date":"2026-11-17T00:00:00.000Z"}]},
			{"iso_3166_1":"GB","release_dates":[{"type":4,"release_date":"2026-11-10T00:00:00.000Z"}]}]}}`, "2026-11-10"},
		{"no dates", `{}`, ""},
	}
	for _, c := range cases {
		var m Movie
		if err := json.Unmarshal([]byte(c.body), &m); err != nil {
			t.Fatal(err)
		}
		if got := m.AvailableFrom(); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
