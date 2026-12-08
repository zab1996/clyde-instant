// Package rank filters and scores releases the way cli_debrid does
// (scraper/functions/filter_results.py and rank_results.py). Behaviour is
// held to cli_debrid's own output by the golden tests in testdata/rank.
package rank

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// This file reproduces fuzzywuzzy 0.18 running on python-Levenshtein, which
// is what cli_debrid ships (requirements: fuzzywuzzy==0.18.0,
// python-Levenshtein==0.27.5). With python-Levenshtein installed,
// fuzzywuzzy's SequenceMatcher is Levenshtein.ratio: the normalised InDel
// similarity, not difflib's.

// indelRatio is Levenshtein.ratio: 1 - indel_distance / (len(a) + len(b)),
// over code points.
func indelRatio(a, b []rune) float64 {
	total := len(a) + len(b)
	if total == 0 {
		return 1
	}
	// Computed as Levenshtein does, 1 - distance/total, not 2*LCS/total: the
	// float results differ (0.42500000000000004 vs 0.425) and fuzz.ratio's
	// rounding then lands on different integers.
	dist := total - 2*lcs(a, b)
	return 1 - float64(dist)/float64(total)
}

func lcs(a, b []rune) int {
	if len(a) < len(b) {
		a, b = b, a
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			switch {
			case a[i-1] == b[j-1]:
				cur[j] = prev[j-1] + 1
			case prev[j] >= cur[j-1]:
				cur[j] = prev[j]
			default:
				cur[j] = cur[j-1]
			}
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// pyRound is Python 3's round(): halves go to the even neighbour.
func pyRound(x float64) int {
	return int(math.RoundToEven(x))
}

// Ratio is fuzz.ratio: 0 when either string is empty, 100 when equal.
func Ratio(a, b string) int {
	if a == "" || b == "" {
		return 0
	}
	if a == b {
		return 100
	}
	return pyRound(100 * indelRatio([]rune(a), []rune(b)))
}

// fullProcess is fuzzywuzzy.utils.full_process with force_ascii=True.
// "ASCII" there means dropping code points 128-255 only (asciionly's
// translation table); Cyrillic or Japanese letters stay. Non-word characters
// (Unicode-aware \W) become spaces, then lowercase and trim.
func fullProcess(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 128 && r <= 255 {
			continue
		}
		if pyWord(r) {
			b.WriteRune(unicode.ToLower(r))
		} else {
			b.WriteByte(' ')
		}
	}
	return strings.TrimSpace(b.String())
}

func sortedTokens(s string) string {
	t := strings.Fields(s)
	sort.Strings(t)
	return strings.Join(t, " ")
}

// TokenSortRatio is fuzz.token_sort_ratio (force_ascii, full_process).
func TokenSortRatio(a, b string) int {
	return Ratio(sortedTokens(fullProcess(a)), sortedTokens(fullProcess(b)))
}

// TokenSetRatio is fuzz.token_set_ratio (force_ascii, full_process).
func TokenSetRatio(a, b string) int {
	p1, p2 := fullProcess(a), fullProcess(b)
	if p1 == "" || p2 == "" {
		return 0
	}
	t1, t2 := tokenSet(p1), tokenSet(p2)
	var inter, d12, d21 []string
	for t := range t1 {
		if t2[t] {
			inter = append(inter, t)
		} else {
			d12 = append(d12, t)
		}
	}
	for t := range t2 {
		if !t1[t] {
			d21 = append(d21, t)
		}
	}
	sort.Strings(inter)
	sort.Strings(d12)
	sort.Strings(d21)
	sect := strings.Join(inter, " ")
	c12 := strings.TrimSpace(sect + " " + strings.Join(d12, " "))
	c21 := strings.TrimSpace(sect + " " + strings.Join(d21, " "))
	sect = strings.TrimSpace(sect)
	return max(Ratio(sect, c12), Ratio(sect, c21), Ratio(c12, c21))
}

func tokenSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, t := range strings.Fields(s) {
		m[t] = true
	}
	return m
}
