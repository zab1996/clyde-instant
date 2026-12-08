package resolve

import (
	"regexp"
	"strings"

	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/scrape"
)

// option is one release to try: on debrid, on Usenet, or on both at once
// when both have it. Neither side is preferred: the better scored copy
// decides its place, and the first copy that is ready plays.
type option struct {
	lead    *rank.Candidate // the better scored copy
	names   []string        // the copies' titles
	torrent *scrape.Result
	nzb     *scrape.Result
}

func (o *option) on() string {
	switch {
	case o.torrent != nil && o.nzb != nil:
		return "debrid + Usenet"
	case o.nzb != nil:
		return "Usenet"
	}
	return "debrid"
}

func (o *option) named(title string) bool {
	for _, n := range o.names {
		if n == title {
			return true
		}
	}
	return false
}

var (
	nameWords = regexp.MustCompile(`[\p{L}\p{N}]+`)
	nameExt   = regexp.MustCompile(`(?i)\.(mkv|mp4|avi|m4v|nzb)$`)
)

// releaseKey is a release's name without punctuation, case or file ending:
// torrent sites and indexers write one release in different ways.
func releaseKey(title string) string {
	title = nameExt.ReplaceAllString(strings.TrimSpace(title), "")
	return strings.ToLower(strings.Join(nameWords.FindAllString(title, -1), " "))
}

// sameSize tells one release's copies from different encodes that share a
// vague name; an unknown size says nothing.
func sameSize(a, b float64) bool {
	return a <= 0 || b <= 0 || (a <= b*1.25 && b <= a*1.25)
}

// pairUp turns the ranking into the releases to try, joining the debrid and
// Usenet copies of one release.
func pairUp(ranked []*rank.Candidate, src map[*rank.Candidate]scrape.Result) []*option {
	var out []*option
	byKey := map[string][]*option{}
	for _, c := range ranked {
		res := src[c]
		isNZB := c.Protocol == "nzb"
		key := releaseKey(c.Title)
		var o *option
		for _, have := range byKey[key] {
			if free := (isNZB && have.nzb == nil) || (!isNZB && have.torrent == nil); free && sameSize(c.SizeGB, have.lead.SizeGB) {
				o = have
				break
			}
		}
		if o == nil {
			o = &option{lead: c}
			out = append(out, o)
			byKey[key] = append(byKey[key], o)
		}
		o.names = append(o.names, c.Title)
		if isNZB {
			o.nzb = &res
		} else {
			o.torrent = &res
		}
	}
	return out
}

// versionSource writes a result's source the way the Version names that
// scraper or indexer, so its priority applies. Clyde names them "NZBGeek_1";
// here an indexer may simply be "NZBGeek". Scoring itself stays Clyde's.
func versionSource(v rank.Version, source string) string {
	names := map[string]any(v)
	if sp, ok := v["scraper_priorities"].(map[string]any); ok && len(sp) > 0 {
		names = sp
	}
	name, rest, split := strings.Cut(source, " - ")
	if _, ok := names[name]; ok || name == "" {
		return source
	}
	for _, want := range []string{name, name + "_1"} {
		for k := range names {
			if strings.EqualFold(k, want) {
				if split {
					return k + " - " + rest
				}
				return k
			}
		}
	}
	return source
}
