package rank

import (
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/zab1996/clyde-instant/internal/lru"
)

// BenchmarkPick ranks the recorded search with the most releases, as opening
// a popular film does.
func BenchmarkPick(b *testing.B) {
	var big goldenDoc
	files, _ := filepath.Glob("../../testdata/rank/golden/*.json.gz")
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			b.Fatal(err)
		}
		zr, err := gzip.NewReader(f)
		if err != nil {
			b.Fatal(err)
		}
		var d goldenDoc
		if err := json.NewDecoder(zr).Decode(&d); err != nil {
			b.Fatal(err)
		}
		f.Close()
		if len(d.Releases) > len(big.Releases) {
			big = d
		}
	}
	v := Version{"max_resolution": "1080p", "resolution_wanted": "<=", "language_code": "en",
		"filter_out": []any{map[string]any{"pattern": `\b(CAM|TS|HDTS)\b`, "source": "both"}}}
	q := FilterQuery{Title: big.Query.Title, Runtime: big.Query.Runtime, Genres: big.Query.Genres}
	if big.Query.Year != nil {
		q.Year = *big.Query.Year
	}
	for _, first := range []bool{true, false} {
		b.Run(map[bool]string{true: "first", false: "again"}[first], func(b *testing.B) {
			for b.Loop() {
				if first {
					parses = lru.New[parse](20_000)
				}
				Pick(candidatesFrom(big), q, v, Settings{FilterTrash: true, ExactTitlePasses: true}, "en", "en")
			}
			b.ReportMetric(float64(len(big.Releases)), "releases")
		})
	}
}
