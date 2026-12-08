package resolve

import (
	"maps"
	"math"
	"strings"

	"github.com/zab1996/clyde-instant/internal/rank"
)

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
