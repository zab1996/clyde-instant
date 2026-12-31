package plextv

import (
	"context"
	"net/url"
)

// Webhooks lists the addresses the owner set on plex.tv (Account >
// Webhooks), read with the server token as a real server does. Empty without
// any.
func (c *Client) Webhooks(ctx context.Context, serverToken string) ([]string, error) {
	var hooks []struct {
		URL string `json:"url"`
	}
	if err := c.getJSON(ctx, apiBase+"/api/v2/user/webhooks", serverToken, &hooks); err != nil {
		return nil, err
	}
	var out []string
	for _, h := range hooks {
		if u, err := url.Parse(h.URL); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			out = append(out, h.URL)
		}
	}
	return out, nil
}
