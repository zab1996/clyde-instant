package pms

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
)

// Before converting, another release of the title may fit what the player
// asked for (a lower quality, a codec it decodes): that one is played
// untouched instead, as Ether does. The swapped release is a view of its
// own (per Version, kind of client and fit), so nobody else's file changes.
// When no release fits, the original is converted as before.

type fitKey struct{}

// FitOf is the fit a resolve is asked for, if any.
func FitOf(ctx context.Context) (compat.Fit, bool) {
	f, ok := ctx.Value(fitKey{}).(compat.Fit)
	return f, ok
}

func withFit(ctx context.Context, f compat.Fit) context.Context {
	return context.WithValue(ctx, fitKey{}, f)
}

const (
	// swapWait bounds finding a fitting release: the player is waiting.
	swapWait = 25 * time.Second
	// swapMiss is how long a fit that found nothing is not looked for again.
	swapMiss = 10 * time.Minute
)

// forClient is the title and plan for a player that does not direct play:
// a fitting release when the original would need its video converted and
// another release can avoid that, else the original with its plan.
func (s *Server) forClient(r *http.Request, m *catalog.Movie) (*catalog.Movie, playPlan) {
	p := s.plan(r, m)
	if p.why == "" || !p.swap || p.fit.Zero() || s.Resolve == nil || !m.Remote() {
		return m, p
	}
	ctx := r.Context()
	k := viewKey{m.ID, s.viewerVersion(ctx), ClientClass(ctx), p.fit.Key()}
	s.vmu.Lock()
	missed := time.Since(s.swapMisses[k]) < swapMiss
	s.vmu.Unlock()
	if missed {
		return m, p
	}
	base := s.libraryItem(ctx, m.ID)
	if base == nil {
		return m, p
	}
	alt := s.viewFor(k, base)
	fctx, cancel := context.WithTimeout(withFit(ctx, p.fit), swapWait)
	defer cancel()
	ar := r.WithContext(fctx)
	if s.needsResolve(ar, alt) {
		if err := s.Resolve(fctx, alt); err != nil {
			s.missedSwap(k)
			slog.Info("no other release fits this player; converting", "title", m.DisplayTitle(), "fits", p.fit.Key(), "why", p.why, "err", err)
			return m, p
		}
	}
	ap := s.plan(r, alt)
	fits := ap.why == ""
	if p.burnOnly {
		// It must draw the subtitle in too: one that plays as it is would
		// play without it.
		fits = ap.burnOnly
	}
	if !fits {
		s.missedSwap(k)
		slog.Info("the fitting release still needs converting; converting the original", "title", m.DisplayTitle(), "why", ap.why)
		return m, p
	}
	rel, _ := alt.Origin()
	slog.Info("playing another release instead of converting", "title", m.DisplayTitle(), "release", rel, "fits", p.fit.Key(), "instead_of", p.why)
	return alt, ap
}

func (s *Server) missedSwap(k viewKey) {
	s.vmu.Lock()
	defer s.vmu.Unlock()
	if s.swapMisses == nil {
		s.swapMisses = map[viewKey]time.Time{}
	}
	for x, at := range s.swapMisses {
		if time.Since(at) > swapMiss {
			delete(s.swapMisses, x)
		}
	}
	s.swapMisses[k] = time.Now()
}
