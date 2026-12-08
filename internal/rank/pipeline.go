package rank

import (
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
)

// each runs f for every candidate, on all processors: somebody is waiting for
// the film to start. f may change only its own candidate.
func each(cands []*Candidate, f func(*Candidate)) {
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(cands)) {
		wg.Go(func() {
			for i := next.Add(1) - 1; i < int64(len(cands)); i = next.Add(1) - 1 {
				f(cands[i])
			}
		})
	}
	wg.Wait()
}

// Pick runs the movie pipeline cli_debrid runs before choosing a release:
// parse, filter, drop repeated titles, rank. It returns the kept releases
// best first; rejected candidates keep their Reason.
func Pick(cands []*Candidate, q FilterQuery, v Version, s Settings, prefLang, origLang string) []*Candidate {
	each(cands, func(c *Candidate) {
		c.Parsed, c.SeasonInfo, c.Parenthesized = ParseRelease(c.Title)
	})
	kept := Filter(cands, q, v, s)
	seen := map[string]bool{}
	var unique []*Candidate
	for _, c := range kept {
		// Usenet copies are all scored: indexers have priorities of their
		// own, and the best copy of a title is kept below.
		if c.Protocol == "nzb" {
			unique = append(unique, c)
		} else if !seen[c.Title] {
			seen[c.Title] = true
			unique = append(unique, c)
		}
	}
	rq := Query{Title: q.Title, Year: q.Year, PreferredLanguage: prefLang, TranslatedTitle: q.TranslatedTitle}
	if q.Episode != nil {
		rq.Season, rq.Episode = q.Episode.Season, q.Episode.Episode
	}
	if prefLang != "" {
		rq.OriginalLanguage = origLang
	}
	reparse := func(title string) []string {
		p, _, _ := ParseRelease(title)
		return p.Languages
	}
	each(unique, func(c *Candidate) { Score(c.Release, rq, v, reparse) })
	sort.SliceStable(unique, func(i, j int) bool { return Less(unique[i].Release, unique[j].Release) })
	nzbSeen := map[string]bool{}
	out := unique[:0]
	for _, c := range unique {
		if c.Protocol == "nzb" {
			if nzbSeen[c.Title] {
				continue
			}
			nzbSeen[c.Title] = true
		}
		out = append(out, c)
	}
	return out
}
