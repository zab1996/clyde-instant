package resolve

import (
	"maps"
	"math"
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

// priorities is where a Version keeps its scraper priorities: a map of their
// own, or beside its other settings, as Clyde reads them.
func priorities(v rank.Version) map[string]any {
	if sp, ok := v["scraper_priorities"].(map[string]any); ok && len(sp) > 0 {
		return sp
	}
	return v
}

// priorityKey is the name a Version has a scraper's or indexer's priority
// under, "" for none. Clyde names them "NZBGeek_1"; here an indexer may
// simply be "NZBGeek".
func priorityKey(names map[string]any, name string) string {
	if name == "" {
		return ""
	}
	if _, ok := names[name]; ok {
		return name
	}
	for _, want := range []string{name, name + "_1"} {
		for k := range names {
			if strings.EqualFold(k, want) {
				return k
			}
		}
	}
	return ""
}

// Priority is the points v gives a scraper's or indexer's releases.
func Priority(v rank.Version, name string) float64 {
	names := priorities(v)
	k := priorityKey(names, name)
	if k == "" {
		return 0
	}
	return rank.Version(names).Float(k, 0)
}

// SetPriorities writes points by scraper or indexer name into v, where v
// keeps them. Numbers that did not change are left as they are.
func SetPriorities(v rank.Version, points map[string]float64) {
	names := priorities(v)
	sp, own := v["scraper_priorities"].(map[string]any)
	if own = own && len(sp) > 0; own {
		names = maps.Clone(sp) // v may share it with the saved Version
	}
	set := map[string]any{}
	for name, p := range points {
		if name == "" || p == math.Trunc(Priority(v, name)) { // the editor shows whole points
			continue
		}
		k := priorityKey(names, name)
		if _, others := points[k]; k == "" || (k != name && others) {
			k = name // new, or that key is another one's own name
		}
		set[k] = p
	}
	maps.Copy(names, set)
	if own {
		v["scraper_priorities"] = names
	}
}

// versionSource writes a result's source the way the Version names that
// scraper or indexer, so its priority applies. Scoring itself stays Clyde's.
func versionSource(v rank.Version, source string) string {
	name, rest, split := strings.Cut(source, " - ")
	k := priorityKey(priorities(v), name)
	if k == "" {
		return source
	}
	if split {
		return k + " - " + rest
	}
	return k
}

// RenamePriority is v with the priority of a renamed scraper or indexer under
// its new name; false when there is nothing to change. A Version that already
// has the new name keeps its own number for it. inUse are the names of the
// other scrapers and indexers, whose priorities stay.
func RenamePriority(v rank.Version, from, to string, inUse []string) (rank.Version, bool) {
	names := priorities(v)
	k := priorityKey(names, from)
	if k == "" || to == "" || priorityKey(names, to) != "" {
		return v, false
	}
	out := rank.Version(maps.Clone(map[string]any(v)))
	dst := map[string]any(out)
	if sp, ok := v["scraper_priorities"].(map[string]any); ok && len(sp) > 0 {
		dst = maps.Clone(names)
		out["scraper_priorities"] = dst
	}
	dst[to] = names[k]
	for _, n := range inUse {
		if priorityKey(names, n) == k {
			return out, true
		}
	}
	delete(dst, k)
	return out, true
}
