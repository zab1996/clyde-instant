package pms

import (
	"net/http"
	"slices"
	"sync"
	"time"
)

// What was really played, from the players' own reports. Opening a title's
// details picks a release too, but is not a play: a play starts with a
// client's first "playing" report. Each step goes out as a webhook
// (webhooks.go).

const (
	// keepPlays is how many plays are remembered.
	keepPlays = 50
	// samePlay joins a new session of the same viewer, player and title to the
	// play before it: another quality or sound track starts a new session.
	samePlay = 10 * time.Minute
	// cutGrace is how long a play whose stream was stopped may go on with
	// another stream before it counts as stopped.
	cutGrace = 30 * time.Second
)

// Play is one viewing: the session as last reported.
type Play struct {
	Session
	// Watched is set once it reached the point that counts as watched.
	Watched bool
	// cut is when its stream was stopped while its player had not said
	// stopped: another quality, sound or subtitle, or the end.
	cut time.Time
}

type plays struct {
	mu   sync.Mutex
	list []*Play       // oldest first
	live map[int]*Play // by sessionKey; ended ones too, so a late report starts nothing
}

// note applies a session report and returns the webhook events it makes: none
// for a session that has not played yet or a position report.
func (p *plays) note(ss Session) []webhookEvent {
	cur := p.live[ss.Key]
	if cur == nil {
		return p.begin(ss)
	}
	if cur.State == "stopped" || cur.Key != ss.Key {
		return nil
	}
	if ss.StreamStopped {
		cur.cut = time.Now()
		return nil
	}
	return cur.step(ss)
}

// step moves a play on to a report of its session.
func (x *Play) step(ss Session) []webhookEvent {
	was, started := x.State, x.Started
	if ss.State != "playing" && ss.State != "paused" && ss.State != "stopped" {
		ss.State = was // buffering is not a step of its own
	}
	x.Session, x.cut = ss, time.Time{}
	x.Started = started
	name := map[string]string{"playing": "media.resume", "paused": "media.pause", "stopped": "media.stop"}[ss.State]
	if ss.State == was || name == "" {
		return nil
	}
	return []webhookEvent{{name, x.Session}}
}

// begin takes a session not seen before: a new play once it plays, or the
// rest of one whose stream was stopped or that just ended.
func (p *plays) begin(ss Session) []webhookEvent {
	if ss.State != "playing" && ss.State != "paused" {
		return nil
	}
	if p.live == nil {
		p.live = map[int]*Play{}
	}
	var events []webhookEvent
	for _, x := range p.list {
		if x.Client != ss.Client || x.cut.IsZero() {
			continue
		}
		if x.MovieID == ss.MovieID && x.UserID == ss.UserID {
			p.live[ss.Key] = x
			return x.step(ss)
		}
		events = append(events, x.end()...) // went on to something else
	}
	if ss.State != "playing" {
		return events
	}
	i := slices.IndexFunc(p.list, func(x *Play) bool {
		return x.Client == ss.Client && x.UserID == ss.UserID && x.MovieID == ss.MovieID && ss.LastSeen.Sub(x.LastSeen) < samePlay
	})
	var cur *Play
	if i >= 0 {
		cur = p.list[i]
		started := cur.Started
		cur.Session = ss
		cur.Started = started
	} else {
		cur = &Play{Session: ss}
		p.list = append(p.list, cur)
		if len(p.list) > keepPlays {
			p.list = p.list[len(p.list)-keepPlays:]
		}
	}
	p.live[ss.Key] = cur
	return append(events, webhookEvent{"media.play", cur.Session})
}

// end stops a play whose stream was stopped before.
func (x *Play) end() []webhookEvent {
	ss := x.Session
	ss.State = "stopped"
	return x.step(ss)
}

// endCut ends the plays whose stream was stopped and that did not go on:
// client's play of a title now (its player says stopped, at posMs), or with
// no client everyone's after cutGrace.
func (p *plays) endCut(client string, movie int, posMs int64) []webhookEvent {
	var events []webhookEvent
	for _, x := range p.list {
		if x.cut.IsZero() {
			continue
		}
		if client == "" && time.Since(x.cut) < cutGrace || client != "" && (x.Client != client || x.MovieID != movie) {
			continue
		}
		if posMs > 0 {
			x.PositionMs = posMs
		}
		events = append(events, x.end()...)
	}
	p.forget()
	return events
}

// forget drops ended sessions once there are many.
func (p *plays) forget() {
	if len(p.live) < 2*keepPlays {
		return
	}
	for key, x := range p.live {
		if x.State == "stopped" || x.Key != key {
			delete(p.live, key)
		}
	}
}

// watched marks client's play of a title still going on as watched and
// returns it; false when there is none or it was marked before.
func (p *plays) watched(client string, movie int) (Session, bool) {
	for _, x := range p.live {
		if x.Client == client && x.MovieID == movie && x.State != "stopped" {
			if x.Watched {
				return Session{}, false
			}
			x.Watched = true
			return x.Session, true
		}
	}
	return Session{}, false
}

// Plays are the latest plays, newest first.
func (s *Server) Plays() []Play {
	s.plays.mu.Lock()
	defer s.plays.mu.Unlock()
	out := make([]Play, 0, len(s.plays.list))
	for i := len(s.plays.list) - 1; i >= 0; i-- {
		out = append(out, *s.plays.list[i])
	}
	return out
}

// notePlay follows a session report. Webhooks are queued under the lock, so
// they go out in the order things happened.
func (s *Server) notePlay(ss Session) {
	s.plays.mu.Lock()
	defer s.plays.mu.Unlock()
	s.queueWebhooks(s.plays.note(ss))
}

// endPlays ends plays whose stream was stopped (endCut).
func (s *Server) endPlays(client string, movie int, posMs int64) {
	s.plays.mu.Lock()
	defer s.plays.mu.Unlock()
	s.queueWebhooks(s.plays.endCut(client, movie, posMs))
}

// noteWatched follows a title reaching the end (or its app saying it is
// watched) while the client plays it. Marking a title watched from its page
// is not a viewing and sends nothing, as on PMS.
func (s *Server) noteWatched(r *http.Request, movie int, posMs int64) {
	s.plays.mu.Lock()
	defer s.plays.mu.Unlock()
	ss, ok := s.plays.watched(clientKey(r), movie)
	if !ok {
		return
	}
	if posMs > 0 {
		ss.PositionMs = posMs
	}
	s.queueWebhooks([]webhookEvent{{"media.scrobble", ss}})
}
