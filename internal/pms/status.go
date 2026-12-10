package pms

import (
	"context"
	"net/http"
	"strconv"
)

// Account is what the server knows of a plex.tv account: the name and
// picture the Dashboard shows, and whether it owns the server.
type Account struct {
	Name, Thumb string
	Owner       bool
}

// statusSessions is /status/sessions, the Dashboard's Now Playing: one
// item per playing client with its User, Player and Session, as a real PMS
// answers (testdata/pms/sessions/har-firefox-play.jsonl). The owner sees
// every session; anyone else only their own.
func (s *Server) statusSessions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	me := viewer(ctx)
	owner := s.isOwner(ctx, me)
	c := Container()
	for _, ss := range s.sessions.list() {
		if ss.item == nil || (!owner && ss.UserID != me) {
			continue
		}
		c.Add(s.sessionNode(ctx, ss))
	}
	writeNode(w, r, c)
}

func (s *Server) sessionNode(ctx context.Context, ss Session) *Node {
	// The item as its viewer sees it (their watch state, their Version).
	v := s.movieNode(RequestContext(ctx, ss.UserID, ss.Remote), ss.item, false)
	v.Set("sessionKey", strconv.Itoa(ss.Key))
	v.Set("viewOffset", ss.PositionMs)
	markDecision(v, ss.Mode)

	var acct Account
	if s.Account != nil && ss.UserID != 0 {
		acct = s.Account(ctx, ss.UserID)
	}
	if acct.Name == "" {
		acct.Name = "Unknown"
	}
	user := N("User", "User", A("id", strconv.FormatInt(ss.UserID, 10)), A("title", acct.Name))
	if acct.Thumb != "" {
		user.Set("thumb", acct.Thumb)
	}
	user.Single = true

	state := ss.State
	if state == "" {
		state = "playing"
	}
	title := ss.Device
	if title == "" {
		title = ss.Product
	}
	player := N("Player", "Player",
		A("address", ss.Address), A("device", ss.Device), A("machineIdentifier", ss.Client),
		A("platform", ss.Platform), A("platformVersion", ss.PlatformVersion), A("product", ss.Product),
		A("state", state), A("title", title), A("version", ss.Version),
		A("local", !ss.Remote), A("relayed", false), A("secure", false), A("userID", ss.UserID))
	if ss.Remote {
		player.Set("remotePublicAddress", ss.Address)
	}
	player.Single = true

	location := "lan"
	if ss.Remote {
		location = "wan"
	}
	id := ss.SessionID
	if id == "" {
		id = ss.Client
	}
	session := N("Session", "Session", A("id", id), A("bandwidth", int64(ss.Rate()*8/1000)), A("location", location))
	session.Single = true

	v.Add(user, player, session)
	if t := transcodeNode(ss); t != nil {
		v.Add(t)
	}
	return v
}

// markDecision sets the Part's decision the Dashboard shows (Direct Play,
// Direct Stream, Transcode) and marks the media as the one selected.
func markDecision(v *Node, mode string) {
	decision := "directplay"
	switch mode {
	case ModeDASH, ModeHLS, ModeHTTP:
		decision = "copy"
	case ModeConvert:
		decision = "transcode"
	}
	for _, m := range v.Children {
		if m.Tag != "Media" {
			continue
		}
		m.Set("selected", true)
		for _, p := range m.Children {
			if p.Tag == "Part" {
				p.Set("decision", decision)
				p.Set("selected", true)
			}
		}
	}
}

// transcodeNode describes a stream that is not played as it is: repackaged
// (direct stream) or converted. Direct play has none, as on PMS.
func transcodeNode(ss Session) *Node {
	if ss.Mode == "" || ss.Mode == ModeDirectPlay {
		return nil
	}
	video, audio := "copy", "copy"
	if ss.VideoOut != "" {
		video = "transcode"
	}
	if ss.AudioOut != "" {
		audio = "transcode"
	}
	protocol := map[string]string{ModeDASH: "dash", ModeHLS: "hls", ModeHTTP: "http"}[ss.Mode]
	t := N("TranscodeSession", "TranscodeSession",
		A("key", "/transcode/sessions/"+ss.Client), A("throttled", false),
		A("progress", 0), A("speed", 1), A("duration", ss.DurationMs),
		A("videoDecision", video), A("audioDecision", audio), A("subtitleDecision", "copy"),
		A("protocol", protocol), A("transcodeHwRequested", false))
	if ss.Mode == ModeConvert {
		t.Set("protocol", "hls")
	}
	t.Single = true
	return t
}
