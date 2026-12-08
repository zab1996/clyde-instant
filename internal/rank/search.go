package rank

import (
	"strings"
	"sync"

	"github.com/dlclark/regexp2"
)

// Python's re features (lookaround, \b on Unicode) appear in cli_debrid's own
// patterns and in users' filters, so patterns run on regexp2, not RE2.

var (
	reCacheMu sync.Mutex
	reCache   = map[string]*regexp2.Regexp{}
)

// pyRegexp compiles a Python-style pattern, case-insensitive when ci; nil if
// it does not compile.
func pyRegexp(pattern string, ci bool) *regexp2.Regexp {
	key := pattern
	if ci {
		key = "(?i)" + pattern
	}
	reCacheMu.Lock()
	defer reCacheMu.Unlock()
	if re, ok := reCache[key]; ok {
		return re
	}
	opts := regexp2.RegexOptions(regexp2.None)
	if ci {
		opts |= regexp2.IgnoreCase
	}
	re, err := regexp2.Compile(pattern, opts)
	if err != nil {
		re = nil
	}
	reCache[key] = re
	return re
}

func reSearch(re *regexp2.Regexp, s string) bool {
	if re == nil {
		return false
	}
	ok, err := re.MatchString(s)
	return err == nil && ok
}

func mustRe(pattern string) *regexp2.Regexp {
	re := pyRegexp(pattern, false)
	if re == nil {
		panic("rank: bad built-in pattern " + pattern)
	}
	return re
}

// isRegex is other_functions.is_regex.
func isRegex(pattern string) bool {
	return strings.ContainsAny(pattern, `.*?+^$()[]{}|\`) &&
		!(strings.HasPrefix(pattern, `"`) && strings.HasSuffix(pattern, `"`))
}

// SmartSearch is other_functions.smart_search: "quoted" is a literal
// substring, anything with regex characters a case-insensitive regex search
// (falling back to a substring when it does not compile), else a substring.
func SmartSearch(pattern, text string) bool {
	if len(pattern) >= 2 && strings.HasPrefix(pattern, `"`) && strings.HasSuffix(pattern, `"`) {
		return strings.Contains(strings.ToLower(text), strings.ToLower(pattern[1:len(pattern)-1]))
	}
	if isRegex(pattern) {
		if re := pyRegexp(pattern, true); re != nil {
			return reSearch(re, text)
		}
	}
	return strings.Contains(strings.ToLower(text), strings.ToLower(pattern))
}

var filterPatternNorm = mustRe(`[\s-]+`)

// checkPreferred is rank_results.check_preferred: each pattern scores once,
// and patterns equal after removing spaces/dashes and lowercasing count once.
func checkPreferred(patterns []WeightedPattern, fields []string, bonus bool) float64 {
	score := 0.0
	seen := map[string]bool{}
	for _, p := range patterns {
		norm, _ := filterPatternNorm.Replace(p.Pattern, "", -1, -1)
		norm = strings.ToLower(norm)
		if seen[norm] {
			continue
		}
		for _, f := range fields {
			if SmartSearch(p.Pattern, f) {
				if bonus {
					score += p.Weight
				} else {
					score += -p.Weight
				}
				seen[norm] = true
				break
			}
		}
	}
	return score
}

func regexp2Escape(s string) string { return regexp2.Escape(s) }
