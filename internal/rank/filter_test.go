package rank

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strconv"
	"testing"
)

func candidatesFrom(d goldenDoc) []*Candidate {
	var out []*Candidate
	for _, gp := range d.Releases {
		c := &Candidate{Release: &Release{Title: gp.Title, Parsed: parsedFrom(gp.Parsed),
			Filename: str(gp.Meta, "filename"), BingeGroup: str(gp.Meta, "bingeGroup"), Source: gp.Source},
			ScraperType: gp.ScraperType, Protocol: gp.Protocol}
		if gp.SizeGB != nil {
			c.RawSizeGB = *gp.SizeGB
		}
		var pt string
		json.Unmarshal(gp.Parsed["parenthesized_title"], &pt)
		c.Parenthesized = pt
		var sei struct {
			Seasons    []any  `json:"seasons"`
			Episodes   []any  `json:"episodes"`
			SeasonPack string `json:"season_pack"`
		}
		json.Unmarshal(gp.Parsed["season_episode_info"], &sei)
		c.SeasonInfo = SeasonEpisodeInfo{Seasons: sei.Seasons, Episodes: sei.Episodes, SeasonPack: sei.SeasonPack}
		out = append(out, c)
	}
	return out
}

type goldenQueryExtra struct {
	IMDbID        string   `json:"imdb_id"`
	LanguageCodes []string `json:"language_codes"`
}

// TestFilterMatchesCliDebrid runs every corpus release through the Go filter
// for every version and compares pass/fail, the rejection reason and the
// bitrate handed to the ranker.
func TestFilterMatchesCliDebrid(t *testing.T) {
	versions := loadVersions(t)
	settings := Settings{FilterTrash: true, DisableAdult: false}
	files, _ := filepath.Glob("../../testdata/rank/golden/*.json.gz")
	bad, checked := 0, 0
	for _, f := range files {
		var d goldenDoc
		loadGz(t, f, &d)
		var extra struct {
			Query goldenQueryExtra `json:"query"`
		}
		loadGz(t, f, &extra)
		q := FilterQuery{Title: d.Query.Title, Runtime: d.Query.Runtime, Genres: d.Query.Genres,
			IMDbID: "", LanguageCodes: extra.Query.LanguageCodes}
		if d.Query.Year != nil {
			q.Year = *d.Query.Year
		}
		for _, gv := range d.Versions {
			cands := candidatesFrom(d)
			Filter(cands, q, versions[gv.Version], settings)
			ranked := map[string]goldenRanked{}
			for _, r := range gv.Ranked {
				ranked[r.Title] = r
			}
			for i, c := range cands {
				checked++
				want := gv.Rejected[strconv.Itoa(i)]
				if c.Reason != want {
					if bad < 12 {
						t.Errorf("%s [%s] %q:\n   go:         %q\n   cli_debrid: %q", d.Query.Title, gv.Version, c.Title, c.Reason, want)
					}
					bad++
					continue
				}
				if gr, ok := ranked[c.Title]; ok && c.Reason == "" && firstKept(cands, c) {
					if wb := num(gr.Inputs, "bitrate"); math.Abs(wb-c.BitrateK) > 0.005 {
						if bad < 12 {
							t.Errorf("%s %q: bitrate %.2f, cli_debrid %.2f", d.Query.Title, c.Title, c.BitrateK, wb)
						}
						bad++
					}
				}
			}
		}
	}
	t.Logf("checked %d release decisions", checked)
	if bad > 0 {
		t.Errorf("%d of %d decisions differ", bad, checked)
	}
}

// firstKept: cli_debrid dedupes kept releases by title, keeping the first.
func firstKept(cands []*Candidate, c *Candidate) bool {
	for _, o := range cands {
		if o.Reason == "" && o.Title == c.Title {
			return o == c
		}
	}
	return false
}

func TestAccountScopedFilters(t *testing.T) {
	v := Version{"filter_out": []any{map[string]any{"pattern": `(?-i:WEB-DL|WEB\.(?:x264|H264)|HDTV\.(?:x264|XviD))`, "source": "realdebrid"}}}
	web := "Dune.Part.Two.2024.1080p.WEB-DL.DDP5.1.H.264-FLUX"
	if ok, _ := AccountAllows(web, "", v, "realdebrid"); ok {
		t.Error("WEB-DL release allowed on realdebrid")
	}
	if ok, _ := AccountAllows(web, "", v, "torbox"); !ok {
		t.Error("WEB-DL release refused on torbox")
	}
	if ok, _ := AccountAllows("Dune.Part.Two.2024.1080p.BluRay.x264-ROEN", "", v, "realdebrid"); !ok {
		t.Error("BluRay release refused on realdebrid")
	}
	// The shared filter must ignore the account-scoped pattern.
	c := &Candidate{Release: &Release{Title: web}, RawSizeGB: 5}
	c.Parsed, c.SeasonInfo, _ = ParseRelease(web)
	if kept := Filter([]*Candidate{c}, FilterQuery{Title: "Dune: Part Two", Year: 2024, Runtime: 166}, v, Settings{}); len(kept) != 1 {
		t.Errorf("shared filter dropped it: %s", c.Reason)
	}
}

func TestOtherShowYear(t *testing.T) {
	for _, tc := range []struct {
		release string
		reject  bool
	}{
		{"Doctor Who 2023 S01E01 1080p BluRay x264-GATWA mkv", true},
		{"Doctor.Who.2005.s01e01.Rose.1080p.BluRay.mkv", false},
		{"Doctor Who (2005) - S01E01 - Rose (1080p BluRay x265 Panda).mkv", false},
		{"Doctor.Who.S01E01.1080p-Jaskier.mp4", false},
		{"Doctor Who 1963 S01E01 The Unearthly Child", true},
		{"Doctor Who 2006 S02E01", false}, // a year off: often the season's year
	} {
		if got := otherShowYear(tc.release, "Doctor Who", 2005) != ""; got != tc.reject {
			t.Errorf("%s: rejected=%v, want %v", tc.release, got, tc.reject)
		}
	}
	if otherShowYear("Blade Runner 2049 2017 1080p", "Blade Runner 2049", 2017) != "" {
		t.Error("a year that is part of the title is not another show")
	}
}

// Clyde scopes a filter to one account as "debrid:<provider>": the release
// is then ruled out for that account only, not rejected.
func TestClydeAccountScopedFilters(t *testing.T) {
	v := Version{"filter_out": []any{
		map[string]any{"pattern": "WEB-DL", "source": "debrid:realdebrid"},
		map[string]any{"pattern": "CAM", "source": "debrid:Real-Debrid"},
	}}
	for _, fp := range v.FilterPatterns("filter_out") {
		if fp.Source != "realdebrid" {
			t.Fatalf("source %q, want realdebrid", fp.Source)
		}
	}
	if ok, _ := AccountAllows("Show.S01E01.1080p.WEB-DL.x264-GRP", "", v, "realdebrid"); ok {
		t.Error("Real-Debrid should be ruled out")
	}
	if ok, _ := AccountAllows("Show.S01E01.1080p.WEB-DL.x264-GRP", "", v, "torbox"); !ok {
		t.Error("TorBox should still take it")
	}
}
