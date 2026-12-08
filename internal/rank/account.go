package rank

import (
	"strings"
)

// Account sources scope a filter pattern to one debrid account; the names are
// debrid.Provider.Name() values. cli_debrid only has both/nzb/debrid.
var accountSources = map[string]bool{"realdebrid": true, "torbox": true, "alldebrid": true, "premiumize": true, "debridlink": true}

func IsAccountSource(s string) bool { return accountSources[s] }

// AccountAllows applies a Version's patterns scoped to one debrid account
// (source "realdebrid", "torbox"...) to a release: a matching filter_out, or
// filter_in patterns none of which match, rule the account out for it. Other
// accounts are unaffected. Matching is the same as filter_results': the raw
// name and filename first, then their normalized forms.
func AccountAllows(title, filename string, v Version, account string) (bool, string) {
	raw := []string{title, filename}
	norm := []string{strings.ToLower(NormalizeTitle(title)), ""}
	if filename != "" {
		norm[1] = strings.ToLower(NormalizeTitle(filename))
	}
	matches := func(p string, fields []string) bool {
		for _, f := range fields {
			if f != "" && SmartSearch(p, f) {
				return true
			}
		}
		return false
	}
	for _, fp := range v.FilterPatterns("filter_out") {
		if fp.Source == account && (matches(fp.Pattern, raw) || matches(fp.Pattern, norm)) {
			return false, "filter_out for " + account + ": " + fp.Pattern
		}
	}
	scopedIn, matched := 0, false
	for _, fp := range v.FilterPatterns("filter_in") {
		if fp.Source == account {
			scopedIn++
			matched = matched || matches(fp.Pattern, norm)
		}
	}
	if scopedIn > 0 && !matched {
		return false, "no filter_in for " + account + " matches"
	}
	return true, ""
}
