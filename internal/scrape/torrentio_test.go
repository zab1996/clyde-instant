package scrape

import (
	"compress/gzip"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// TestParseStreamsMatchesCliDebrid feeds the recorded Torrentio responses
// through ParseStreams and compares with cli_debrid's parse_results.
func TestParseStreamsMatchesCliDebrid(t *testing.T) {
	files, _ := filepath.Glob("../../testdata/rank/corpus/*.json.gz")
	if len(files) == 0 {
		t.Fatal("no corpus")
	}
	n, bad := 0, 0
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			t.Fatal(err)
		}
		zr, _ := gzip.NewReader(fh)
		var doc struct {
			Raw struct {
				Streams []Stream `json:"streams"`
			} `json:"torrentio_raw"`
			Results []struct {
				Title    string  `json:"title"`
				Size     float64 `json:"size"`
				Source   string  `json:"source"`
				Magnet   string  `json:"magnet"`
				Seeders  int     `json:"seeders"`
				InfoHash string  `json:"info_hash"`
			} `json:"results"`
		}
		if err := json.NewDecoder(zr).Decode(&doc); err != nil {
			t.Fatal(err)
		}
		fh.Close()
		got := ParseStreams(doc.Raw.Streams, "Torrentio")
		if len(got) != len(doc.Results) {
			t.Fatalf("%s: %d results, cli_debrid %d", f, len(got), len(doc.Results))
		}
		for i, w := range doc.Results {
			n++
			g := got[i]
			if g.Title != w.Title || math.Abs(g.SizeGB-w.Size) > 1e-9 || g.Source != w.Source ||
				g.Magnet != w.Magnet || g.Seeders != w.Seeders || g.InfoHash != w.InfoHash {
				if bad < 5 {
					t.Errorf("%s #%d:\n  go:  %+v\n  cli: %+v", filepath.Base(f), i, g, w)
				}
				bad++
			}
		}
	}
	t.Logf("compared %d streams", n)
	if bad > 0 {
		t.Errorf("%d of %d streams differ", bad, n)
	}
}
