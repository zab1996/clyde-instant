package pms

import (
	"context"
	"net"
	"net/http"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
)

type classKey struct{}

type awayKey struct{}

// withAway records whether the request comes from away from home: any
// address that is not private (home network), loopback or link-local. Friends,
// the forwarded port and Plex's relay all count as away.
func withAway(r *http.Request) *http.Request {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	away := ip != nil && !(ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast())
	return r.WithContext(context.WithValue(r.Context(), awayKey{}, away))
}

// Away reports whether a request (context) comes from away from home.
func Away(ctx context.Context) bool {
	a, _ := ctx.Value(awayKey{}).(bool)
	return a
}

// withClientClass records whether the request comes from a browser.
func withClientClass(r *http.Request) *http.Request {
	c := compat.ClassOf(plexParam(r, "X-Plex-Product"), plexParam(r, "X-Plex-Platform"))
	return r.WithContext(context.WithValue(r.Context(), classKey{}, c))
}

// ClientClass is the kind of client a request (context) comes from.
func ClientClass(ctx context.Context) compat.Class {
	c, _ := ctx.Value(classKey{}).(compat.Class)
	return c
}

// needsResolve: no release yet, one picked before the Versions changed, or
// (with direct play only) one a browser cannot play; never while somebody is
// streaming this view of the title: its file must not change under a viewer.
func (s *Server) needsResolve(r *http.Request, m *catalog.Movie) bool {
	if !m.Remote() || s.Resolve == nil {
		return false
	}
	if m.StreamURL() == "" {
		return true
	}
	outdated := s.Outdated != nil && s.Outdated(m)
	if !outdated && !s.wrongForClient(r.Context(), m) {
		return false
	}
	return !s.sessions.playing(m)
}

// wrongForClient: with direct play only, a browser gets a release it can play.
func (s *Server) wrongForClient(ctx context.Context, m *catalog.Movie) bool {
	class := ClientClass(ctx)
	if !s.directPlayOnly() || class == compat.Native {
		return false
	}
	ok, _ := compat.Playable(class, m.Info(), s.defaultAudio(ctx, m), s.convertBrowserAudio())
	return !ok
}

// browserRemux reports a browser request: with direct play only, browsers
// alone may get a file repackaged (container only, nothing re-encoded).
func browserRemux(r *http.Request) bool { return ClientClass(r.Context()) == compat.Browser }

// conversionRefused: direct play only refuses any repackaging, except for a
// browser playing a file whose video and audio it decodes, where only the
// container changes (and the sound, when the owner allows that).
func (s *Server) conversionRefused(r *http.Request, m *catalog.Movie) bool {
	if !s.directPlayOnly() {
		return false
	}
	if browserRemux(r) {
		ok, _ := compat.Playable(compat.Browser, m.Info(), s.audioTrack(r.Context(), m), s.convertBrowserAudio())
		return !ok
	}
	return true
}

// RequestContext is ctx as a request from viewer (plex.tv account id, 0
// none), at home or away, would carry it: for work done outside a request
// and for tests.
func RequestContext(ctx context.Context, viewer int64, away bool) context.Context {
	return context.WithValue(withViewer(ctx, viewer), awayKey{}, away)
}
