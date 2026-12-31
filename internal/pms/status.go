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
	// Username is the plex.tv username, which Name is not for someone with
	// a display name; empty for a managed Home user.
	Username string
	Owner    bool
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
	for i, ch := range v.Children {
		if ch.Tag == "Media" { // with its tracks, which the Dashboard names
			v.Children[i] = s.mediaFor(RequestContext(ctx, ss.UserID, ss.Remote), ss.item, true)
		}
	}
	v.Set("sessionKey", strconv.Itoa(ss.Key))
	v.Set("viewOffset", ss.PositionMs)
	markDecision(v, ss)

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

// markDecision marks the media as the one selected, keeps the tracks in use
// (the video, the chosen sound and subtitle) and says how each is delivered,
// as PMS does: the Dashboard's Video, Audio and Subtitle lines read the tracks
// and show "None" without them. A direct stream is a "transcode" part whose
// tracks are copied.
func markDecision(v *Node, ss Session) {
	direct := ss.Mode == "" || ss.Mode == ModeDirectPlay
	for _, m := range v.Children {
		if m.Tag != "Media" {
			continue
		}
		m.Set("selected", true)
		for _, p := range m.Children {
			if p.Tag != "Part" {
				continue
			}
			p.Set("selected", true)
			if direct {
				p.Set("decision", "directplay")
			} else {
				p.Set("decision", "transcode")
			}
			kept := p.Children[:0]
			for _, st := range p.Children {
				kind := attr(st, "streamType")
				if kind != 1 && attr(st, "selected") != true {
					continue
				}
				kept = append(kept, st)
				if direct {
					continue
				}
				decision := "copy"
				switch {
				case kind == 1 && ss.VideoOut != "", kind == 2 && ss.AudioOut != "":
					decision = "transcode"
				case kind == 3 && ss.Burn:
					decision = "burn"
				}
				st.Set("decision", decision)
			}
			p.Children = kept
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
	subtitle := "copy"
	if ss.Burn {
		subtitle = "burn"
	}
	protocol := map[string]string{ModeDASH: "dash", ModeHLS: "hls", ModeHTTP: "http"}[ss.Mode]
	t := N("TranscodeSession", "TranscodeSession",
		A("key", "/transcode/sessions/"+ss.Client), A("throttled", false),
		A("progress", 0), A("speed", 1), A("duration", ss.DurationMs),
		A("videoDecision", video), A("audioDecision", audio), A("subtitleDecision", subtitle),
		A("protocol", protocol), A("transcodeHwRequested", false))
	if ss.Mode == ModeConvert {
		t.Set("protocol", "hls")
	}
	t.Single = true
	return t
}
