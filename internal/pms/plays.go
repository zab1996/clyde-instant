package pms

import (
	"net/http"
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
)

// Play is one viewing: the session as last reported.
type Play struct {
	Session
	// Watched is set once it reached the point that counts as watched.
	Watched bool
}

type plays struct {
	mu   sync.Mutex
	list []*Play       // oldest first
	live map[int]*Play // by sessionKey; ended ones too, so a late report starts nothing
}

// note applies a session report and returns the webhook event it is, "" for
// none (a session that has not played yet, a position report).
func (p *plays) note(ss Session) string {
	cur := p.live[ss.Key]
	if cur == nil {
		if ss.State != "playing" {
			return ""
		}
		if p.live == nil {
			p.live = map[int]*Play{}
		}
		cur = p.start(ss)
		p.live[ss.Key] = cur
		return "media.play"
	}
	was := cur.State
	if was == "stopped" || cur.Key != ss.Key {
		return ""
	}
	started, state := cur.Started, ss.State
	if state != "playing" && state != "paused" && state != "stopped" {
		state = was // buffering is not a step of its own
	}
	cur.Session = ss
	cur.Started, cur.State = started, state
	switch {
	case state == was:
		return ""
	case state == "stopped":
		p.forget()
		return "media.stop"
	case state == "paused":
		return "media.pause"
	}
	return "media.resume"
}

// start adds a play, or goes on with the one it continues.
func (p *plays) start(ss Session) *Play {
	for _, x := range p.list {
		if x.Client == ss.Client && x.UserID == ss.UserID && x.MovieID == ss.MovieID && ss.LastSeen.Sub(x.LastSeen) < samePlay {
			started := x.Started
			x.Session = ss
			x.Started = started
			return x
		}
	}
	x := &Play{Session: ss}
	p.list = append(p.list, x)
	if len(p.list) > keepPlays {
		p.list = p.list[len(p.list)-keepPlays:]
	}
	return x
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
	if event := s.plays.note(ss); event != "" {
		s.queueWebhook(event, ss)
	}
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
	s.queueWebhook("media.scrobble", ss)
}
