package resolve

import (
	"context"
	"sort"

	"github.com/zab1996/clyde-instant/internal/rank"
)

// Options narrow a resolve to what one kind of client can play.
type Options struct {
	// Key separates its cached resolutions from the default ones.
	Key string
	// Allow judges a release by name and, when the scraper gave one, the
	// file name: not allowed is dropped (with why), a bonus moves it up.
	Allow func(title, file string) (ok bool, why string, bonus float64)
	// Fits says why a ranked release is not for this client ("" when it is),
	// knowing its parsed resolution and estimated bitrate.
	Fits func(rel *rank.Release) string
	// Accept checks a working link before it is chosen (e.g. probes the
	// file); an error moves on to the next release without ranking again.
	Accept func(ctx context.Context, res *Resolution) error
	// Skip says why a release need not be tried, "" to try it. It is asked
	// just before, so what Accept found out so far counts.
	Skip func(title, file string) string
	// MaxAccept bounds how many links Accept may turn down (0: no bound).
	MaxAccept int
	// DryRun stops after ranking: nothing is added to a debrid account.
	DryRun bool
	// FallbackFrom names the Version this one is the fallback of (for the
	// record); FallbackWhy is why that Version played nothing.
	FallbackFrom, FallbackWhy string
	// Next is the Version tried after this one when it plays nothing.
	Next string
	// Exclude are releases already found unplayable for this client.
	Exclude map[string]bool
}

// narrow applies a client's Options to the ranking: disallowed and excluded
// releases are dropped (recorded with the reason), bonuses re-sort it.
func (r *Resolver) narrow(ranked []*rank.Candidate, opts Options) ([]*rank.Candidate, map[string]float64) {
	type scored struct {
		c     *rank.Candidate
		score float64
	}
	var keep []scored
	for _, c := range ranked {
		if opts.Exclude[c.Title] {
			c.Reason = "Tried for this device: not playable as it is"
			continue
		}
		if opts.Fits != nil {
			if why := opts.Fits(c.Release); why != "" {
				c.Reason = why
				continue
			}
		}
		bonus := 0.0
		if opts.Allow != nil {
			ok, why, b := opts.Allow(c.Title, c.File)
			if !ok {
				c.Reason = why
				continue
			}
			bonus = b
		}
		keep = append(keep, scored{c, c.Score.Total + bonus})
	}
	sort.SliceStable(keep, func(i, j int) bool { return keep[i].score > keep[j].score })
	out := make([]*rank.Candidate, len(keep))
	bonus := map[string]float64{}
	for i, k := range keep {
		out[i] = k.c
		if b := k.score - k.c.Score.Total; b != 0 {
			bonus[k.c.Title] = b
		}
	}
	return out, bonus
}
