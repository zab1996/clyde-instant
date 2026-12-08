package pms

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// Getting the next episode ready while this one ends, so it starts at once.

const (
	// prepareBefore the end the next episode's release is picked: late enough
	// that it will probably be watched and its link is fresh, early enough for
	// a slow search. Never in the first half, for short episodes.
	prepareBefore = 10 * time.Minute
	// prepareAgain keeps one that failed from being tried on every report.
	prepareAgain = 30 * time.Minute
	// playAgain is how long a title counts as started: a client asks several
	// times when it begins to play.
	playAgain = 10 * time.Minute
)

// recent remembers when something was last done for an item.
type recent map[string]time.Time

// due reports whether key was not done within d, and marks it done.
func (r recent) due(key string, d time.Duration) bool {
	now := time.Now()
	for k, t := range r {
		if now.Sub(t) > time.Hour {
			delete(r, k)
		}
	}
	if t, ok := r[key]; ok && now.Sub(t) < d {
		return false
	}
	r[key] = now
	return true
}

// prepareNext picks the release of the episode after m once the viewer is
// near the end. Nothing is asked twice: opening the episode finds it ready.
func (s *Server) prepareNext(r *http.Request, m *catalog.Movie, state string, posMs, durMs int64) {
	left := time.Duration(durMs-posMs) * time.Millisecond
	if !m.IsEpisode() || s.Resolve == nil || state != "playing" || durMs <= 0 || posMs < durMs/2 || left > prepareBefore {
		return
	}
	key := strconv.Itoa(m.ID) + "|" + s.tagOf(r.Context(), m)
	s.mu.Lock()
	if s.prepared == nil {
		s.prepared = recent{}
	}
	due := s.prepared.due(key, prepareAgain)
	s.mu.Unlock()
	if !due {
		return
	}
	// The report is answered at once; the work goes on for the same viewer
	// and kind of client.
	r = r.WithContext(context.WithoutCancel(r.Context()))
	go func() {
		next := s.view(r.Context(), s.nextEpisode(r.Context(), m))
		if next == nil || !s.needsResolve(r, next) {
			return
		}
		start := time.Now()
		if err := s.Resolve(r.Context(), next); err != nil {
			slog.Info("next episode not ready yet; it is tried again when opened", "title", next.DisplayTitle(), "err", err)
			return
		}
		slog.Info("next episode is ready", "title", next.DisplayTitle(), "took", time.Since(start).Round(time.Millisecond))
	}()
}

// playStarting runs the PlayStarting hook. again is for requests that may
// follow one that ran it already: a client that moves on to the next episode
// by itself makes no new play queue, only a decision.
func (s *Server) playStarting(ctx context.Context, m *catalog.Movie, again bool) {
	if s.PlayStarting == nil {
		return
	}
	key := strconv.Itoa(m.ID) + "|" + s.tagOf(ctx, m)
	s.mu.Lock()
	if s.started == nil {
		s.started = recent{}
	}
	if again && !s.started.due(key, playAgain) {
		s.mu.Unlock()
		return
	}
	s.started[key] = time.Now()
	s.mu.Unlock()
	s.PlayStarting(ctx, m)
}
