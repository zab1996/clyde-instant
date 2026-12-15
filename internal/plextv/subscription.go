package plextv

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Subscription is the owner's Plex Pass, as a real server reports it to the
// apps: myPlexSubscription and ownerFeatures on the server root. Without it
// Plex apps take the server for one with no Plex Pass and ask friends who
// play from outside the home to buy a Remote Watch Pass.
type Subscription struct {
	Active bool
	// Features are the entitlements: plex.tv's feature UUIDs (newer apps
	// match these) and names (older apps), each once.
	Features []string
}

// Subscription reads the owner's Plex Pass with the server token: the
// account's subscription (/api/v2/user) and its features (/api/v2/features).
func (c *Client) Subscription(ctx context.Context, serverToken string) (Subscription, error) {
	var user struct {
		Subscription struct {
			Active   bool     `json:"active"`
			Status   string   `json:"status"`
			Features []string `json:"features"`
		} `json:"subscription"`
	}
	if err := c.getJSON(ctx, "https://plex.tv/api/v2/user?includeSubscriptions=1", serverToken, &user); err != nil {
		return Subscription{}, err
	}
	var features []struct {
		ID   string `json:"id"`
		UUID string `json:"uuid"`
	}
	if err := c.getJSON(ctx, "https://plex.tv/api/v2/features", serverToken, &features); err != nil {
		return Subscription{}, err
	}
	sub := Subscription{Active: user.Subscription.Active || strings.EqualFold(user.Subscription.Status, "active")}
	seen := map[string]bool{}
	add := func(v string) {
		if v = strings.TrimSpace(v); v != "" && !seen[v] {
			seen[v] = true
			sub.Features = append(sub.Features, v)
		}
	}
	for _, f := range features {
		add(f.UUID)
	}
	for _, f := range features {
		add(f.ID)
	}
	for _, name := range user.Subscription.Features {
		add(name)
	}
	return sub, nil
}

func (c *Client) getJSON(ctx context.Context, u, token string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	c.headers(req)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Token", token)
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("plex.tv %s: HTTP %d", req.URL.Path, resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("plex.tv %s: %w", req.URL.Path, err)
	}
	return nil
}
