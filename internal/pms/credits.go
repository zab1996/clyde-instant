package pms

import (
	"context"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// As on PMS, a title counts as watched when its credits start, if that is
// before 90 %: long credits are where people stop.

const (
	// creditsFrom is how far in credits must start to count. Named chapters
	// and crowd-sourced times can also mean opening credits.
	creditsFrom = 0.75
	// creditsAgain is how long until credits not found are looked up again
	// (TheIntroDB could not be reached).
	creditsAgain = 10 * time.Minute
	keepCredits  = 200
)

type creditsTime struct {
	durMs   int64 // of the release it is for
	startMs int64 // 0: none known
	at      time.Time
}

// creditsStart is where m's credits start, 0 when not known (yet). It never
// waits: the first report of a play looks them up in the background, long
// before they come.
func (s *Server) creditsStart(ctx context.Context, m *catalog.Movie) int64 {
	info := m.Info()
	if s.Markers == nil || info == nil || info.Placeholder || info.DurationMs <= 0 {
		return 0
	}
	dur := info.DurationMs
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.credits[m.ID]
	if ok && c.durMs == dur && (c.startMs > 0 || time.Since(c.at) < creditsAgain) {
		return c.startMs
	}
	if s.credits == nil {
		s.credits = map[int]creditsTime{}
	}
	if len(s.credits) >= keepCredits {
		for id, old := range s.credits {
			if time.Since(old.at) > creditsAgain {
				delete(s.credits, id) // looked up again if still playing
			}
		}
	}
	s.credits[m.ID] = creditsTime{durMs: dur, at: time.Now()}
	ctx = context.WithoutCancel(ctx)
	go func() {
		var start int64
		for _, mk := range s.Markers(ctx, m) { // by start
			if mk.Type == "credits" && float64(mk.StartMs) >= creditsFrom*float64(dur) {
				start = mk.StartMs
				break
			}
		}
		if start == 0 {
			return
		}
		s.mu.Lock()
		s.credits[m.ID] = creditsTime{durMs: dur, startMs: start, at: time.Now()}
		s.mu.Unlock()
	}()
	return 0
}
