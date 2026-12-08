package rank

import (
	"compress/gzip"
	"encoding/json"
	"os"
	"testing"
)

type vector struct {
	A, B          string
	NormA         string `json:"norm_a"`
	NormB         string `json:"norm_b"`
	Ratio         int    `json:"ratio"`
	RatioNorm     int    `json:"ratio_norm"`
	TokenSort     int    `json:"token_sort"`
	TokenSortNorm int    `json:"token_sort_norm"`
	TokenSet      int    `json:"token_set"`
	TokenSetNorm  int    `json:"token_set_norm"`
}

func loadGz(t *testing.T, path string, v any) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(zr).Decode(v); err != nil {
		t.Fatal(err)
	}
}

// TestHelpersMatchCliDebrid checks normalize_title and the fuzzywuzzy scores
// against values cli_debrid computed for every corpus title.
func TestHelpersMatchCliDebrid(t *testing.T) {
	var vs []vector
	loadGz(t, "../../testdata/rank/vectors.json.gz", &vs)
	fails := map[string]int{}
	report := func(kind string, v vector, got, want any) {
		if fails[kind] < 5 {
			t.Errorf("%s(%q, %q) = %v, cli_debrid %v", kind, v.A, v.B, got, want)
		}
		fails[kind]++
	}
	for _, v := range vs {
		if g := NormalizeTitle(v.A); g != v.NormA {
			report("normalize", v, g, v.NormA)
		}
		if g := NormalizeTitle(v.B); g != v.NormB {
			report("normalize", v, g, v.NormB)
		}
		checks := []struct {
			kind      string
			got, want int
		}{
			{"ratio", Ratio(v.A, v.B), v.Ratio},
			{"ratio_norm", Ratio(v.NormA, v.NormB), v.RatioNorm},
			{"token_sort", TokenSortRatio(v.A, v.B), v.TokenSort},
			{"token_sort_norm", TokenSortRatio(v.NormA, v.NormB), v.TokenSortNorm},
			{"token_set", TokenSetRatio(v.A, v.B), v.TokenSet},
			{"token_set_norm", TokenSetRatio(v.NormA, v.NormB), v.TokenSetNorm},
		}
		for _, c := range checks {
			if c.got != c.want {
				report(c.kind, v, c.got, c.want)
			}
		}
	}
	for k, n := range fails {
		t.Errorf("%s: %d of %d vectors differ", k, n, len(vs))
	}
}
