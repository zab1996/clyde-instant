package rank

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

// TestParserMatchesCliDebrid compares ParseRelease (go-ptt + the wrapper)
// with cli_debrid's parse of every corpus release, field by field, on the
// fields filtering and ranking read. It logs the mismatch rate per field and
// fails above the accepted rate.
func TestParserMatchesCliDebrid(t *testing.T) {
	files, _ := filepath.Glob("../../testdata/rank/golden/*.json.gz")
	type miss struct{ title, got, want string }
	misses := map[string][]miss{}
	total := 0
	for _, f := range files {
		var d goldenDoc
		loadGz(t, f, &d)
		for _, gp := range d.Releases {
			total++
			want := parsedFrom(gp.Parsed)
			got, si, paren := ParseRelease(gp.Title)
			var wsi struct {
				Seasons    []any  `json:"seasons"`
				Episodes   []any  `json:"episodes"`
				SeasonPack string `json:"season_pack"`
			}
			json.Unmarshal(gp.Parsed["season_episode_info"], &wsi)
			var wparen string
			json.Unmarshal(gp.Parsed["parenthesized_title"], &wparen)
			cmp := func(field string, g, w any) {
				if !reflect.DeepEqual(g, w) {
					misses[field] = append(misses[field], miss{gp.Title, fmt.Sprint(g), fmt.Sprint(w)})
				}
			}
			cmp("title", got.Title, want.Title)
			cmp("year", fmt.Sprint(got.Years), fmt.Sprint(want.Years))
			cmp("resolution", got.Resolution, want.Resolution)
			cmp("is_hdr", got.IsHDR, want.IsHDR)
			cmp("languages", fmt.Sprint(got.Languages), fmt.Sprint(want.Languages))
			cmp("country", got.Country, want.Country)
			cmp("trash", got.Trash, want.Trash)
			cmp("documentary", got.Documentary, want.Documentary)
			cmp("season_pack", si.SeasonPack, wsi.SeasonPack)
			cmp("seasons", fmt.Sprint(si.Seasons), fmt.Sprint(wsi.Seasons))
			cmp("episodes", fmt.Sprint(si.Episodes), fmt.Sprint(wsi.Episodes))
			cmp("parenthesized", paren, wparen)
		}
	}
	var fields []string
	for f := range misses {
		fields = append(fields, f)
	}
	sort.Strings(fields)
	for _, f := range fields {
		ms := misses[f]
		t.Logf("%-14s %4d/%d differ (%.1f%%)", f, len(ms), total, 100*float64(len(ms))/float64(total))
		for i, m := range ms {
			if i == 3 {
				break
			}
			t.Logf("     %q: go %q, cli_debrid %q", m.title, m.got, m.want)
		}
	}
	// go-ptt is not parsett; what remains are collection/multi-film titles
	// and odd episode markers. The end-to-end pick test bounds the effect.
	const allowed = 0.03
	for f, ms := range misses {
		if rate := float64(len(ms)) / float64(total); rate > allowed {
			t.Errorf("%s differs on %.1f%% of releases (allowed %.0f%%)", f, 100*rate, 100*allowed)
		}
	}
}
