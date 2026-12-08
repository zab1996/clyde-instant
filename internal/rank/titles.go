package rank

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Title comparison: the helpers of filter_results that tell another film or
// show from a differently written name.

func titleWords(normalized string) map[string]bool {
	out := map[string]bool{}
	for _, w := range titleWordSplitRe.Split(normalized, -1) {
		if w != "" && !isDigits(w) && !titleFiller[w] {
			out[w] = true
		}
	}
	return out
}

func sortedJoin(m map[string]bool) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, "")
}

// swapsATitleWord is _swaps_a_title_word.
func swapsATitleWord(parsed, target string) bool {
	pw, tw := titleWords(parsed), titleWords(target)
	if len(pw) == 0 || len(tw) == 0 {
		return false
	}
	if sortedJoin(pw) == sortedJoin(tw) || notLetterRe.ReplaceAllString(parsed, "") == notLetterRe.ReplaceAllString(target, "") {
		return false
	}
	unmatched := func(words, others map[string]bool) bool {
		for w := range words {
			found := false
			for o := range others {
				if w == o || Ratio(w, o) >= 85 {
					found = true
					break
				}
			}
			if !found {
				return true
			}
		}
		return false
	}
	return unmatched(pw, tw) && unmatched(tw, pw)
}

// insertsATitleWord is _inserts_a_title_word.
func insertsATitleWord(parsed, target string) bool {
	words := func(s string) []string {
		var out []string
		for _, w := range titleWordSplitRe.Split(s, -1) {
			if w != "" && !titleFiller[w] && !isDigits(w) {
				out = append(out, w)
			}
		}
		return out
	}
	p, t := words(parsed), words(target)
	if len(t) < 2 || len(p) <= len(t) {
		return false
	}
	var positions []int
	j := 0
	for _, w := range t {
		for j < len(p) && p[j] != w {
			j++
		}
		if j == len(p) {
			return false
		}
		positions = append(positions, j)
		j++
	}
	return positions[len(positions)-1]-positions[0]+1 > len(t)
}

// titleBeforeMarkers is ptt_parser.title_before_markers.
func titleBeforeMarkers(title string) string {
	name := title
	if m, _ := wrappedRe.FindStringMatch(title); m != nil {
		name = m.GroupByName("inner").String()
	}
	name, _ = leadingTagsRe.Replace(name, "", -1, 1)
	m, _ := titleEndRe.FindStringMatch(name)
	if m == nil {
		return ""
	}
	cut, _ := titleCutRe.Replace(string([]rune(name)[:m.Index]), " ", -1, -1)
	return strings.TrimSpace(cut)
}

type dbSeries struct {
	name string
	ids  []string
}

var dragonBallSeries = []dbSeries{
	{"daima", []string{"dragon ball daima", "dragonball daima", "dbdaima", "ドラゴンボールdaima", "dragon ball daima 2024", "dragonball daima 2024"}},
	{"super", []string{"dragon ball super", "dragonball super", "dbs", "ドラゴンボールsuper", "dragon ball super 2015", "dragonball super 2015"}},
	{"kai", []string{"dragon ball kai", "dragonball kai", "dbkai", "ドラゴンボールkai", "dragon ball kai 2009", "dragonball kai 2009", "dragon ball z kai", "dragonball z kai", "dbz kai"}},
	{"gt", []string{"dragon ball gt", "dragonball gt", "dbgt", "ドラゴンボールgt", "dragon ball gt 1996", "dragonball gt 1996"}},
	{"z", []string{"dragon ball z", "dragonball z", "dbz", "ドラゴンボールz", "ドラゴンボールz", "dragon ball z 1989", "dragonball z 1989"}},
	{"original", []string{"dragon ball", "dragonball", "ドラゴンボール", "dragon ball 1986", "dragonball 1986"}},
}

// dragonBallMismatch is filter_results' Dragon Ball series check (anime).
// The ambiguity penalty it applies only changes a value that is not read
// again, so only the rejection matters.
func dragonBallMismatch(nq, nResult, nParsed string) string {
	qn := strings.TrimSpace(strings.ReplaceAll(nq, ".", " "))
	rn := strings.TrimSpace(strings.ReplaceAll(nResult, ".", " "))
	pn := strings.TrimSpace(strings.ReplaceAll(nParsed, ".", " "))
	querySeries, resultSeries := "", ""
	for _, s := range dragonBallSeries {
		if anySubstring(qn, s.ids) {
			querySeries = s.name
			break
		}
	}
	for _, s := range dragonBallSeries {
		if anySubstring(rn, s.ids) || (pn != "" && anySubstring(pn, s.ids)) {
			resultSeries = s.name
			break
		}
	}
	if querySeries != "" && resultSeries != "" && querySeries != resultSeries {
		return fmt.Sprintf("Dragon Ball series mismatch: searching for %s, found %s", strings.ToUpper(querySeries), strings.ToUpper(resultSeries))
	}
	return ""
}

func nonDigitWords(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Split(s, ".") {
		if w != "" && !isDigits(w) {
			m[strings.ToLower(w)] = true
		}
	}
	return m
}

var wordRe = regexp.MustCompile(`[\p{L}\p{N}]+`)

// otherShowYear rejects a release of another show with the same name: the
// title followed by a year that is not this show's ("Doctor Who 2023" for
// the 2005 show). Clyde does not check this; picking the wrong series plays
// a wrong episode, so here it is an error, not a preference.
func otherShowYear(release, title string, year int) string {
	if year == 0 {
		return ""
	}
	rel := wordRe.FindAllString(strings.ToLower(release), -1)
	want := wordRe.FindAllString(strings.ToLower(title), -1)
	if len(want) == 0 || len(rel) <= len(want) {
		return ""
	}
	for i, w := range want {
		if rel[i] != w {
			return ""
		}
	}
	next := rel[len(want)]
	if len(next) != 4 || (next[:2] != "19" && next[:2] != "20") {
		return ""
	}
	y, err := strconv.Atoi(next)
	if err != nil || y == year || y == year-1 || y == year+1 {
		return ""
	}
	return fmt.Sprintf("Another show with this name (%d, wanted %d)", y, year)
}
