package resolve

import (
	"context"
	"log/slog"
	"strings"

	"github.com/zab1996/clyde-instant/internal/rank"
)

// MaxFallbacks bounds a chain of fallback Versions (A -> B -> C -> D).
const MaxFallbacks = 3

// FallbackOf is a Version's fallback Version as Clyde stores it ("None" or
// missing: none).
func FallbackOf(v rank.Version) string {
	fb := strings.TrimSpace(v.String("fallback_version", ""))
	if strings.EqualFold(fb, "none") {
		return ""
	}
	return fb
}

// ResolveFallback resolves with a Version and, when it plays nothing (no
// release passes its filters, or none of its releases works), with its
// fallback Version, following the chain as Clyde does when an item fails;
// loops and missing Versions end it. The search is cached, so a fallback
// costs no new scraping. It returns the Version that played.
func (r *Resolver) ResolveFallback(ctx context.Context, m Movie, name string, v rank.Version,
	lookup func(string) (rank.Version, bool), opts Options) (*Resolution, string, error) {
	tried := map[string]bool{}
	var firstErr error
	for step := 0; ; step++ {
		tried[name] = true
		next := FallbackOf(v)
		nv, exists := lookup(next)
		if opts.Next = ""; exists && !tried[next] && step < MaxFallbacks {
			opts.Next = next
		}
		res, err := r.ResolveWith(ctx, m, name, v, opts)
		if err == nil {
			return res, name, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if ctx.Err() != nil || next == "" || tried[next] || step >= MaxFallbacks {
			return nil, name, firstErr
		}
		if !exists {
			slog.Warn("fallback Version does not exist", "version", name, "fallback", next)
			return nil, name, firstErr
		}
		opts.FallbackFrom, opts.FallbackWhy = name, err.Error()
		name, v = next, nv
	}
}
