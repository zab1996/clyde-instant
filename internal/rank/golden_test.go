package rank

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

type goldenQuery struct {
	Title            string `json:"title"`
	Year             *int   `json:"year"`
	OriginalLanguage string `json:"original_language"`
	Runtime          int    `json:"runtime"`
	Genres           []string
}

type goldenParsed struct {
	Title       string                     `json:"title"`
	Parsed      map[string]json.RawMessage `json:"parsed"`
	SizeGB      *float64                   `json:"size_gb"`
	Source      string                     `json:"source"`
	ScraperType string                     `json:"scraper_type"`
	Protocol    string                     `json:"protocol"`
	Meta        map[string]any             `json:"additional_metadata"`
}

type goldenRanked struct {
	Title          string         `json:"title"`
	Inputs         map[string]any `json:"inputs"`
	Meta           map[string]any `json:"additional_metadata"`
	AudioLanguages []string       `json:"audio_languages"`
	Total          float64        `json:"total_score"`
}

type goldenVersion struct {
	Version           string            `json:"version"`
	PreferredLanguage string            `json:"preferred_language"`
	Rejected          map[string]string `json:"rejected"`
	Ranked            []goldenRanked    `json:"ranked"`
}

type goldenDoc struct {
	Query    goldenQuery     `json:"query"`
	Releases []goldenParsed  `json:"releases"`
	Versions []goldenVersion `json:"versions"`
}

func loadVersions(t *testing.T) map[string]Version {
	t.Helper()
	var cfg struct {
		Scraping struct {
			Versions map[string]Version `json:"versions"`
		}
	}
	raw, err := os.ReadFile("../../testdata/rank/config.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	out := cfg.Scraping.Versions
	var presets map[string]Version
	raw, err = os.ReadFile("../../testdata/rank/presets.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &presets); err != nil {
		t.Fatal(err)
	}
	for k, v := range presets {
		out["preset:"+k] = v
	}
	return out
}

func loadGolden(t *testing.T) []goldenDoc {
	t.Helper()
	files, _ := filepath.Glob("../../testdata/rank/golden/*.json.gz")
	if len(files) == 0 {
		t.Fatal("no golden files")
	}
	var docs []goldenDoc
	for _, f := range files {
		var d goldenDoc
		loadGz(t, f, &d)
		docs = append(docs, d)
	}
	return docs
}

// intsOf reads PTT's year/season/episode: null, an int or a list of ints.
func intsOf(raw json.RawMessage) []int {
	if len(raw) == 0 || string(raw) == "null" {
		return nil // json.Unmarshal would leave 0 in an int for null
	}
	var one int
	if json.Unmarshal(raw, &one) == nil {
		return []int{one}
	}
	var many []int
	if json.Unmarshal(raw, &many) == nil {
		return many
	}
	return nil
}

func parsedFrom(m map[string]json.RawMessage) Parsed {
	var p Parsed
	str := func(k string) string {
		var s string
		json.Unmarshal(m[k], &s)
		return s
	}
	p.Title, p.Resolution, p.Country = str("title"), str("resolution"), str("country")
	json.Unmarshal(m["resolution_rank"], &p.ResolutionRank)
	json.Unmarshal(m["is_hdr"], &p.IsHDR)
	json.Unmarshal(m["dubbed"], &p.Dubbed)
	json.Unmarshal(m["trash"], &p.Trash)
	json.Unmarshal(m["documentary"], &p.Documentary)
	json.Unmarshal(m["languages"], &p.Languages)
	p.Years = intsOf(m["year"])
	p.YearList = len(m["year"]) > 0 && m["year"][0] == '['
	return p
}

func num(m map[string]any, k string) float64 {
	f, _ := m[k].(float64)
	return f
}

func str(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func releaseFrom(gr goldenRanked, gp goldenParsed) *Release {
	in := gr.Inputs
	r := &Release{
		Title: gr.Title, Parsed: parsedFrom(gp.Parsed),
		SizeGB: num(in, "size"), BitrateK: num(in, "bitrate"),
		Filename: str(gr.Meta, "filename"), BingeGroup: str(gr.Meta, "bingeGroup"),
		Scraper: str(in, "scraper"), ScraperInstance: str(in, "scraper_instance"), Source: str(in, "source"),
		ScraperPriority: num(in, "scraper_priority"), MediaCountry: str(in, "media_country_code"),
		LanguageCodePenalty: num(in, "language_code_mismatch_penalty") + num(in, "language_code_missing_penalty") +
			num(in, "language_code_unexpected_penalty"),
		AudioLanguages: gr.AudioLanguages,
	}
	r.HasLanguageCodes, _ = in["has_language_codes"].(bool)
	r.IsAnime, _ = in["is_anime"].(bool)
	if codes, ok := in["detected_language_codes"].([]any); ok {
		for _, c := range codes {
			r.DetectedLanguageCodes = append(r.DetectedLanguageCodes, c.(string))
		}
	}
	if r.AudioLanguages == nil {
		r.AudioLanguages = []string{}
	}
	return r
}

// TestScoreMatchesCliDebrid scores every release cli_debrid kept, with the
// inputs it had, and checks each total and the final order.
func TestScoreMatchesCliDebrid(t *testing.T) {
	versions := loadVersions(t)
	totalBad, orderBad, n := 0, 0, 0
	for _, d := range loadGolden(t) {
		for _, gv := range d.Versions {
			v, ok := versions[gv.Version]
			if !ok {
				t.Fatalf("unknown version %q", gv.Version)
			}
			q := Query{Title: d.Query.Title, PreferredLanguage: gv.PreferredLanguage}
			if d.Query.Year != nil {
				q.Year = *d.Query.Year
			}
			if gv.PreferredLanguage != "" {
				q.OriginalLanguage = d.Query.OriginalLanguage
			}
			byTitle := map[string]goldenParsed{}
			for _, gp := range d.Releases {
				if _, ok := byTitle[gp.Title]; !ok {
					byTitle[gp.Title] = gp
				}
			}
			var rs []*Release
			for _, gr := range gv.Ranked {
				r := releaseFrom(gr, byTitle[gr.Title])
				Score(r, q, v, nil)
				n++
				if got := pyRound2(r.Score.Total); math.Abs(got-gr.Total) > 0.011 {
					if totalBad < 8 {
						t.Errorf("%s [%s] %q: total %.2f, cli_debrid %.2f (%+v)", d.Query.Title, gv.Version, gr.Title, got, gr.Total, r.Score)
					}
					totalBad++
				}
				rs = append(rs, r)
			}
			sort.SliceStable(rs, func(i, j int) bool { return Less(rs[i], rs[j]) })
			for i := range rs {
				if rs[i].Title != gv.Ranked[i].Title {
					if orderBad < 5 {
						t.Errorf("%s [%s]: position %d is %q, cli_debrid has %q", d.Query.Title, gv.Version, i, rs[i].Title, gv.Ranked[i].Title)
					}
					orderBad++
					break
				}
			}
		}
	}
	t.Logf("scored %d releases", n)
	if totalBad > 0 || orderBad > 0 {
		t.Errorf("%d totals and %d orderings differ", totalBad, orderBad)
	}
}
