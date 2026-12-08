package scrape

import (
	"slices"
	"sync"
	"time"
)

// Text searches that every episode of a season repeats ("Show S01" on
// Jackett, the show's title on Nyaa) are kept a while, so a binge asks once.
const (
	reuseTTL = 6 * time.Hour
	reuseMax = 500
)

type reuseHit struct {
	rs []Result
	at time.Time
}

var reused = struct {
	mu sync.Mutex
	m  map[string]reuseHit
}{m: map[string]reuseHit{}}

// Reuse answers from a fresh earlier answer under key, else asks and keeps
// the answer; a failure is not kept. Each caller gets its own copy.
func Reuse(key string, ask func() ([]Result, error)) ([]Result, error) {
	reused.mu.Lock()
	h, ok := reused.m[key]
	reused.mu.Unlock()
	if ok && time.Since(h.at) < reuseTTL {
		return slices.Clone(h.rs), nil
	}
	rs, err := ask()
	if err != nil {
		return nil, err
	}
	reused.mu.Lock()
	if len(reused.m) >= reuseMax {
		for k, h := range reused.m {
			if time.Since(h.at) >= reuseTTL {
				delete(reused.m, k)
			}
		}
		if len(reused.m) >= reuseMax {
			reused.m = map[string]reuseHit{}
		}
	}
	reused.m[key] = reuseHit{rs, time.Now()}
	reused.mu.Unlock()
	return slices.Clone(rs), nil
}
