package pms

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/redact"
)

// Plex webhooks. A real server calls the addresses under the owner's plex.tv
// account (Account > Webhooks, a Plex Pass feature) when something plays, is
// paused, stops or was watched; trackers (Scrob, Trakt scrobblers) and home
// automation listen to them. The owner's are called for everyone's plays,
// with the viewer named in Account.

const (
	webhookQueue   = 200
	webhookTimeout = 10 * time.Second
)

type webhookEvent struct {
	name string
	ss   Session
}

// webhookClient sends them; a slow listener is given up on.
var webhookClient = &http.Client{Timeout: webhookTimeout}

// queueWebhooks hands events to SendWebhooks. It never waits: playback goes
// first, and with nobody taking them events are dropped.
func (s *Server) queueWebhooks(events []webhookEvent) {
	if s.Webhooks == nil {
		return
	}
	for _, ev := range events {
		select {
		case s.webhooks <- ev:
		default:
			slog.Warn("webhook dropped: too many waiting", "event", ev.name)
		}
	}
}

// SendWebhooks sends queued webhooks, in order, until ctx is done.
func (s *Server) SendWebhooks(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-s.webhooks:
			s.sendWebhook(ctx, ev)
		}
	}
}

func (s *Server) sendWebhook(ctx context.Context, ev webhookEvent) {
	// An address just added on plex.tv counts from the next play.
	urls, err := s.Webhooks(ctx, ev.name == "media.play")
	if err != nil {
		slog.Warn("could not read the owner's webhooks from plex.tv", "err", err)
	}
	if len(urls) == 0 {
		return
	}
	payload, err := json.Marshal(s.webhookPayload(ctx, ev))
	if err != nil {
		slog.Warn("webhook", "err", err)
		return
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, _ := form.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="payload"`}, "Content-Type": {"application/json"}})
	_, _ = part.Write(payload)
	_ = form.Close()

	var wg sync.WaitGroup
	for _, u := range urls {
		wg.Go(func() {
			// Only the site is logged: these addresses hold keys.
			site := "?"
			if p, err := url.Parse(u); err == nil {
				site = p.Host
			}
			if err := postWebhook(ctx, u, form.FormDataContentType(), body.Bytes()); err != nil {
				slog.Warn("webhook not delivered", "event", ev.name, "title", ev.ss.Title, "to", site, "err", err)
				return
			}
			slog.Info("webhook sent", "event", ev.name, "title", ev.ss.Title, "to", site)
		})
	}
	wg.Wait()
}

func postWebhook(ctx context.Context, u, contentType string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return redact.Err(err)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "PlexMediaServer/"+Version)
	resp, err := webhookClient.Do(req)
	if err != nil {
		return redact.Err(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

// webhookPayload is what PMS sends: the event, who and where, and the title.
func (s *Server) webhookPayload(ctx context.Context, ev webhookEvent) map[string]any {
	ss, m := ev.ss, ev.ss.item
	// Session.Remote is about the title (not a local file), not the player.
	away := awayAddress(ss.Address)
	server, _ := s.identityNames()
	acct := Account{Owner: true}
	if s.Account != nil {
		acct = s.Account(ctx, ss.UserID)
	}
	// Trackers are set up with the Plex username, not the display name.
	name := acct.Username
	if name == "" {
		name = acct.Name
	}
	if name == "" {
		name = "Unknown" // listeners take no name for the owner's play
	}
	id := ss.UserID
	if acct.Owner {
		id = 1 // the owner's id on their own server
	}
	player := ss.Device
	if player == "" {
		player = ss.Product
	}

	v := s.movieNode(RequestContext(ctx, ss.UserID, away), m, false)
	kept := v.Children[:0]
	for _, ch := range v.Children {
		if ch.Tag != "Media" { // PMS leaves the file out
			kept = append(kept, ch)
		}
	}
	v.Children = kept
	v.Set("viewOffset", ss.PositionMs)
	if ss.DurationMs > 0 {
		v.Set("duration", ss.DurationMs)
	}
	guid := func(format string, id any) { v.Add(N("Guid", "Guid", A("id", fmt.Sprintf(format, id)))) }
	if m.IsEpisode() {
		v.Set("librarySectionType", "show")
		// The list view's guid holds the show's id and listeners would take
		// it for the episode's. The episode has its own, the show goes
		// where PMS puts it.
		v.Unset("guid")
		v.Set("grandparentGuid", fmt.Sprintf("tmdb://%d", m.Show.TMDBID))
		if m.EpisodeTMDBID != 0 {
			v.Set("guid", fmt.Sprintf("tmdb://%d", m.EpisodeTMDBID))
			guid("tmdb://%d", m.EpisodeTMDBID)
		}
	} else {
		v.Set("librarySectionType", "movie")
		if m.TMDBID != 0 {
			guid("tmdb://%d", m.TMDBID)
		}
		if m.IMDbID != "" {
			guid("imdb://%s", m.IMDbID)
		}
	}

	return map[string]any{
		"event": ev.name,
		"user":  acct.Owner, // the viewer is the one whose webhook this is
		"owner": true,
		"Account": map[string]any{
			"id": id, "title": name, "thumb": acct.Thumb},
		"Server": map[string]any{"title": server, "uuid": s.MachineID},
		"Player": map[string]any{
			"local": !away, "publicAddress": ss.Address, "title": player, "uuid": ss.Client},
		"Metadata": v.jsonValue(),
	}
}
