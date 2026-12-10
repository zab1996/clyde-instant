package pms

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Live notifications: /:/websockets/notifications (Plex apps, Plex Web) and
// /:/eventsource/notifications (other Plex servers, newer apps). Only the
// "playing" kind is sent: it is what the Dashboard's Now Playing listens to
// before it reads /status/sessions again.

// notifyPing is how often an idle channel is pinged, as PMS does.
const notifyPing = 10 * time.Second

type notice struct {
	kind   string // "playing"
	userID int64  // whose it is: the owner sees all, others only their own
	ws     []byte // {"NotificationContainer":{...}}
	sse    []byte // {"PlaySessionStateNotification":{...}}
}

type listener struct {
	userID int64
	owner  bool
	kinds  map[string]bool // nil: every kind
	ch     chan notice
}

type notifier struct {
	mu        sync.Mutex
	listeners map[*listener]struct{}
}

func (n *notifier) add(l *listener) {
	n.mu.Lock()
	if n.listeners == nil {
		n.listeners = map[*listener]struct{}{}
	}
	n.listeners[l] = struct{}{}
	n.mu.Unlock()
}

func (n *notifier) remove(l *listener) {
	n.mu.Lock()
	delete(n.listeners, l)
	n.mu.Unlock()
}

// send hands a notice to every listener allowed to see it. A listener that
// is not keeping up loses the notice rather than holding up playback.
func (n *notifier) send(m notice) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for l := range n.listeners {
		if !l.owner && l.userID != m.userID {
			continue
		}
		if l.kinds != nil && !l.kinds[m.kind] {
			continue
		}
		select {
		case l.ch <- m:
		default:
		}
	}
}

// playingNotice is PMS's PlaySessionStateNotification for a session.
func playingNotice(s Session) notice {
	item := map[string]any{
		"sessionKey":       fmt.Sprint(s.Key),
		"clientIdentifier": s.Client,
		"guid":             "",
		"ratingKey":        fmt.Sprint(s.MovieID),
		"url":              "",
		"key":              fmt.Sprintf("/library/metadata/%d", s.MovieID),
		"viewOffset":       s.PositionMs,
		"state":            s.State,
	}
	ws, _ := json.Marshal(map[string]any{"NotificationContainer": map[string]any{
		"type": "playing", "size": 1, "PlaySessionStateNotification": []any{item},
	}})
	sse, _ := json.Marshal(map[string]any{"PlaySessionStateNotification": item})
	return notice{kind: "playing", userID: s.UserID, ws: ws, sse: sse}
}

// sessionChanged reports a session start, timeline or stop to listeners.
func (s *Server) sessionChanged(ss Session) {
	if ss.MovieID == 0 {
		return
	}
	s.notifier.send(playingNotice(ss))
}

// listenerFor builds the request's listener: its account, whether that is
// the owner, and the kinds it asked for (filters=playing,activity,...).
func (s *Server) listenerFor(r *http.Request) *listener {
	id := viewer(r.Context())
	l := &listener{userID: id, owner: s.isOwner(r.Context(), id), ch: make(chan notice, 32)}
	if f := r.URL.Query().Get("filters"); f != "" {
		l.kinds = map[string]bool{}
		for _, k := range strings.Split(f, ",") {
			l.kinds[strings.TrimSpace(k)] = true
		}
	}
	return l
}

// isOwner reports whether account id owns the server. With no way to tell
// (no Account hook, tests), everyone is treated as the owner, which is
// what a single-person server is.
func (s *Server) isOwner(ctx context.Context, id int64) bool {
	if s.Account == nil {
		return true
	}
	return s.Account(ctx, id).Owner
}

func (s *Server) websocketNotifications(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true}) // the token already authorised it
	if err != nil {
		slog.Debug("websocket notifications", "err", err)
		return
	}
	defer c.CloseNow()
	l := s.listenerFor(r)
	s.notifier.add(l)
	defer s.notifier.remove(l)
	ctx := c.CloseRead(r.Context()) // what the client sends has no meaning here
	ping := time.NewTicker(notifyPing)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			pctx, cancel := context.WithTimeout(ctx, notifyPing)
			err := c.Ping(pctx)
			cancel()
			if err != nil {
				return
			}
		case m := <-l.ch:
			wctx, cancel := context.WithTimeout(ctx, notifyPing)
			err := c.Write(wctx, websocket.MessageText, m.ws)
			cancel()
			if err != nil {
				return
			}
		}
	}
}

func (s *Server) eventsourceNotifications(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	l := s.listenerFor(r)
	s.notifier.add(l)
	defer s.notifier.remove(l)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Plex-Protocol", "1.0")
	w.WriteHeader(http.StatusOK)
	write := func(format string, args ...any) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(2 * time.Minute))
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !write(": connected\n\n") {
		return
	}
	ping := time.NewTicker(notifyPing)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			if !write("event: ping\ndata: {}\n\n") {
				return
			}
		case m := <-l.ch:
			if !write("event: %s\ndata: %s\n\n", m.kind, m.sse) {
				return
			}
		}
	}
}
