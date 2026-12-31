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
	return r.WithContext(context.WithValue(r.Context(), awayKey{}, awayAddress(host)))
}

// awayAddress reports whether an address is away from home: a known one that
// is not private.
func awayAddress(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && !(ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast())
}

// Away reports whether a request (context) comes from away from home.
func Away(ctx context.Context) bool {
	a, _ := ctx.Value(awayKey{}).(bool)
	return a
}

// withClientClass records whether the request comes from a browser.
func withClientClass(r *http.Request) *http.Request {
	c := compat.ClassOf(plexParam(r, "X-Plex-Product"), plexParam(r, "X-Plex-Platform"))
	ctx := context.WithValue(r.Context(), classKey{}, c)
	return r.WithContext(context.WithValue(ctx, rokuKey{}, isRoku(r)))
}

type rokuKey struct{}

// hidesImageSubs: with direct play only, picture subtitles (PGS, VobSub)
// are not listed to players that cannot draw them themselves (Plex for
// Roku, browsers): nothing could draw them in. Other apps draw them while
// they direct play, as from PMS.
func (s *Server) hidesImageSubs(ctx context.Context) bool {
	return s.directPlayOnly() && !s.drawsImageSubs(ctx)
}

// drawsImageSubs: the player draws picture subtitles itself (not Plex for
// Roku, not a browser).
func (s *Server) drawsImageSubs(ctx context.Context) bool {
	roku, _ := ctx.Value(rokuKey{}).(bool)
	return !roku && ClientClass(ctx) != compat.Browser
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

// browserRemux reports a browser request: with direct play only, a browser
// gets a release it can play repackaged (container only, nothing
// re-encoded, the sound converted when the owner allows that).
func browserRemux(r *http.Request) bool { return ClientClass(r.Context()) == compat.Browser }

// conversionRefused: with direct play only, a browser is refused a file
// whose video or sound it cannot decode. Apps are judged by their plan
// (planRefused), once it is known.
func (s *Server) conversionRefused(r *http.Request, m *catalog.Movie) bool {
	if !s.directPlayOnly() || !browserRemux(r) {
		return false
	}
	ok, _ := compat.Playable(compat.Browser, m.Info(), s.audioTrack(r.Context(), m), s.convertBrowserAudio())
	return !ok
}

// planRefused: with direct play only an app may get a direct stream, the
// file's own video and sound in another container (scumball: a server that
// cannot convert, where the phone app only plays a direct stream), but
// nothing re-encoded.
func (s *Server) planRefused(r *http.Request, p playPlan) bool {
	return s.directPlayOnly() && !browserRemux(r) && (p.why != "" || p.out.Audio.Convert)
}

// RequestContext is ctx as a request from viewer (plex.tv account id, 0
// none), at home or away, would carry it: for work done outside a request
// and for tests.
func RequestContext(ctx context.Context, viewer int64, away bool) context.Context {
	return context.WithValue(withViewer(ctx, viewer), awayKey{}, away)
}
