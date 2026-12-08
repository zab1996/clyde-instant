package rank

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/lru"
)

// TestPipelinePicksWhatCliDebridPicks runs the whole Go pipeline (go-ptt
// parse included) on the raw corpus and compares the chosen release with
// cli_debrid's for every movie and version.
func TestPipelinePicksWhatCliDebridPicks(t *testing.T) {
	versions := loadVersions(t)
	files, _ := filepath.Glob("../../testdata/rank/golden/*.json.gz")
	runs, top1, top5, emptyAgree := 0, 0, 0, 0
	for _, f := range files {
		var d goldenDoc
		loadGz(t, f, &d)
		var extra struct {
			Query goldenQueryExtra `json:"query"`
		}
		loadGz(t, f, &extra)
		q := FilterQuery{Title: d.Query.Title, Runtime: d.Query.Runtime, Genres: d.Query.Genres, LanguageCodes: extra.Query.LanguageCodes}
		if d.Query.Year != nil {
			q.Year = *d.Query.Year
		}
		for _, gv := range d.Versions {
			runs++
			cands := candidatesFrom(d)
			got := Pick(cands, q, versions[gv.Version], Settings{FilterTrash: true}, gv.PreferredLanguage, d.Query.OriginalLanguage)
			switch {
			case len(gv.Ranked) == 0 && len(got) == 0:
				emptyAgree++
				top1++
				top5++
				continue
			case len(gv.Ranked) == 0 || len(got) == 0:
				t.Logf("%s [%s]: go kept %d, cli_debrid kept %d", d.Query.Title, gv.Version, len(got), len(gv.Ranked))
				continue
			}
			if got[0].Title == gv.Ranked[0].Title {
				top1++
			} else {
				t.Logf("%s [%s]: go picks %q, cli_debrid picks %q", d.Query.Title, gv.Version, got[0].Title, gv.Ranked[0].Title)
			}
			for i := 0; i < 5 && i < len(got); i++ {
				if got[i].Title == gv.Ranked[0].Title {
					top5++
					break
				}
			}
		}
	}
	t.Logf("same first pick: %d/%d runs (%d where both keep nothing); cli_debrid's pick in Go's top 5: %d/%d", top1, runs, emptyAgree, top5, runs)
	if float64(top1)/float64(runs) < 0.95 {
		t.Errorf("first-pick agreement %d/%d is below 95%%", top1, runs)
	}
}

// TestExactTitlePassesFixesShortTitles: with ExactTitlePasses, short titles
// that cli_debrid can never match (Up, Her, RRR, 1917) keep their releases,
// and no other movie's first pick changes.
func TestExactTitlePassesFixesShortTitles(t *testing.T) {
	versions := loadVersions(t)
	files, _ := filepath.Glob("../../testdata/rank/golden/*.json.gz")
	short := map[string]bool{"Up": true, "Her": true, "RRR": true, "1917": true}
	for _, f := range files {
		var d goldenDoc
		loadGz(t, f, &d)
		var extra struct {
			Query goldenQueryExtra `json:"query"`
		}
		loadGz(t, f, &extra)
		q := FilterQuery{Title: d.Query.Title, Runtime: d.Query.Runtime, Genres: d.Query.Genres, LanguageCodes: extra.Query.LanguageCodes}
		if d.Query.Year != nil {
			q.Year = *d.Query.Year
		}
		gv := d.Versions[0] // 1080p debrid first: the most permissive live Version
		for _, v := range d.Versions {
			if v.Version == "1080p debrid first" {
				gv = v
			}
		}
		off := Pick(candidatesFrom(d), q, versions[gv.Version], Settings{FilterTrash: true}, gv.PreferredLanguage, d.Query.OriginalLanguage)
		on := Pick(candidatesFrom(d), q, versions[gv.Version], Settings{FilterTrash: true, ExactTitlePasses: true}, gv.PreferredLanguage, d.Query.OriginalLanguage)
		switch {
		case short[d.Query.Title]:
			if len(off) != 0 || len(on) == 0 {
				t.Errorf("%s: kept %d without the fix, %d with it; want 0 and some", d.Query.Title, len(off), len(on))
			}
		case len(off) > 0 && (len(on) == 0 || on[0].Title != off[0].Title):
			t.Errorf("%s: the fix changed the pick from %q", d.Query.Title, off[0].Title)
		}
	}
}

// Working on all processors and remembering parsed names must not change
// what is picked, why others are rejected, or any score.
func TestPickIsTheSameEveryTime(t *testing.T) {
	v := Version{"max_resolution": "1080p", "resolution_wanted": "<=", "language_code": "en"}
	for _, d := range loadGolden(t)[:4] {
		q := FilterQuery{Title: d.Query.Title, Runtime: d.Query.Runtime, Genres: d.Query.Genres}
		if d.Query.Year != nil {
			q.Year = *d.Query.Year
		}
		run := func() string {
			cands := candidatesFrom(d)
			var b strings.Builder
			for _, c := range Pick(cands, q, v, Settings{FilterTrash: true, ExactTitlePasses: true}, "en", "en") {
				fmt.Fprintln(&b, c.Title, c.Source, c.Score.Total)
			}
			for _, c := range cands {
				fmt.Fprintln(&b, c.Title, c.Reason)
			}
			return b.String()
		}
		old := runtime.GOMAXPROCS(1)
		parses = lru.New[parse](20_000)
		want := run()
		runtime.GOMAXPROCS(max(old, 8))
		parses = lru.New[parse](20_000)
		for range 3 {
			if got := run(); got != want {
				t.Errorf("%s: another result in parallel or from remembered names", d.Query.Title)
			}
		}
		runtime.GOMAXPROCS(old)
	}
}
