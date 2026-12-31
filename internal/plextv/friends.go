package plextv

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// serversBase is where a server asks about its own shares (what PMS calls).
const serversBase = "https://servers.plex.tv"

// Friend is someone the owner shares this server with on plex.tv. Their Plex
// apps send Token, a token for this server alone.
type Friend struct {
	ID   int64
	Name string
	// Username is the plex.tv username; Name may be a display name.
	Username string
	Thumb    string // avatar address, when plex.tv gives one
	Token    string
	// The owner's limits on the share, as plex.tv writes them, e.g.
	// "contentRating=G,PG" or "contentRating!=R|label!=Kids". Empty: none.
	FilterMovies, FilterTV string
}

type friendsCache struct {
	list    []Friend
	checked time.Time
	asked   time.Time // last attempt, failed ones included
}

// friendsTTL is how long the share list is reused. An unknown token asks
// again sooner (friendsRetry), so a new share works within a minute.
const (
	friendsTTL   = 10 * time.Minute
	friendsRetry = time.Minute
)

// Friends lists the accepted shares of this server, using the server token.
// fresh asks plex.tv again unless it was asked within the last minute.
func (c *Client) Friends(ctx context.Context, serverToken string, fresh bool) ([]Friend, error) {
	c.mu.Lock()
	known := c.friends
	c.mu.Unlock()
	due := time.Since(known.checked) >= friendsTTL || (fresh && time.Since(known.asked) >= friendsRetry)
	if known.list != nil && !due {
		return known.list, nil
	}
	if known.list == nil && time.Since(known.asked) < friendsRetry {
		return nil, nil // plex.tv just failed; don't ask on every request
	}
	c.mu.Lock()
	c.friends.asked = time.Now()
	c.mu.Unlock()
	list, err := c.accessTokens(ctx, serverToken)
	if err != nil {
		if known.list != nil && time.Since(known.checked) < staleTTL {
			slog.Warn("plex.tv cannot be asked; using the known friends", "err", err)
			return known.list, nil
		}
		return nil, err
	}
	if list == nil {
		list = []Friend{}
	}
	c.mu.Lock()
	c.friends = friendsCache{list: list, checked: time.Now(), asked: time.Now()}
	c.mu.Unlock()
	return list, nil
}

// accessTokens reads GET servers.plex.tv/api/v2/server/access_tokens: every
// token that may use this server, with the friend's account on an <invited>
// child and the share's limits on a <settings> child.
func (c *Client) accessTokens(ctx context.Context, serverToken string) ([]Friend, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		serversBase+"/api/v2/server/access_tokens?auth_token="+url.QueryEscape(serverToken), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/xml")
	req.Header.Set("X-Plex-Client-Identifier", c.MachineID)
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("plex.tv access tokens: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	return parseAccessTokens(body)
}

func parseAccessTokens(body []byte) ([]Friend, error) {
	var doc struct {
		Tokens []struct {
			Token    string `xml:"token,attr"`
			Owned    string `xml:"owned,attr"`
			Disabled string `xml:"tokenDisabled,attr"`
			ID       string `xml:"id,attr"`
			UserID   string `xml:"userID,attr"`
			Username string `xml:"username,attr"`
			Title    string `xml:"title,attr"`
			Thumb    string `xml:"thumb,attr"`
			Invited  *struct {
				ID       string `xml:"id,attr"`
				Username string `xml:"username,attr"`
				Title    string `xml:"title,attr"`
				Thumb    string `xml:"thumb,attr"`
			} `xml:"invited"`
			Settings *struct {
				FilterMovies     string `xml:"filterMovies,attr"`
				FilterTelevision string `xml:"filterTelevision,attr"`
			} `xml:"settings"`
			FilterMovies     string `xml:"filterMovies,attr"`
			FilterTelevision string `xml:"filterTelevision,attr"`
		} `xml:"token"`
	}
	if err := xml.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("plex.tv access tokens: %w", err)
	}
	var out []Friend
	for _, t := range doc.Tokens {
		if t.Token == "" || t.Owned == "1" || t.Disabled == "1" {
			continue // the owner's own devices, or a revoked share
		}
		f := Friend{Token: t.Token, Name: first(t.Title, t.Username), Username: t.Username, Thumb: t.Thumb, FilterMovies: t.FilterMovies, FilterTV: t.FilterTelevision}
		f.ID, _ = strconv.ParseInt(first(t.ID, t.UserID), 10, 64)
		if inv := t.Invited; inv != nil {
			if f.ID == 0 {
				f.ID, _ = strconv.ParseInt(inv.ID, 10, 64)
			}
			if f.Name == "" {
				f.Name = first(inv.Title, inv.Username)
			}
			f.Username = first(f.Username, inv.Username)
			f.Thumb = first(f.Thumb, inv.Thumb)
		}
		if s := t.Settings; s != nil {
			f.FilterMovies, f.FilterTV = first(s.FilterMovies, f.FilterMovies), first(s.FilterTelevision, f.FilterTV)
		}
		if f.ID == 0 {
			continue
		}
		out = append(out, f)
	}
	return out, nil
}

func first(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
