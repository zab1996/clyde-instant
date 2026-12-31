// Package plextv registers Clyde Instant with plex.tv so the official Plex apps can
// find it, and checks client tokens against the owner account.
//
// The calls mirror what a real PMS makes (see the lab server's debug log):
// claim/exchange once, then PUT /api/v2/devices/<id> with the connection URIs.
package plextv

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/redact"
)

const (
	apiBase      = "https://plex.tv"
	deviceName   = "Clyde Instant"
	tokenTTL     = 10 * time.Minute
	staleTTL     = 24 * time.Hour // a known answer still counts this long while plex.tv is down
	publishEvery = 10 * time.Minute
)

// DefaultProduct is the product name plex.tv records for the server. Plex Web
// (and, it appears, the other official apps) only list resources whose product
// is exactly "Plex Media Server"; anything else becomes a hidden "secondary"
// server. See docs/decisions.md before changing or relying on this.
const DefaultProduct = "Plex Media Server"

type Client struct {
	MachineID string
	Version   string
	Product   string
	HTTP      *http.Client
	// Sections are the libraries registered with the server; plex.tv offers
	// only these when the owner shares the server. Optional.
	Sections func() []Section

	mu      sync.Mutex
	tokens  map[string]tokenCheck
	home    homeCache
	friends friendsCache
}

type homeCache struct {
	ids       map[int64]string // account id -> name
	usernames map[int64]string // account id -> username; managed users have none
	checked   time.Time
}

// homeTTL is how long the Plex Home member list is reused.
const homeTTL = 10 * time.Minute

// HomeUsers lists the owner's Plex Home members (the owner included), by
// account id, using the server token. Only the server's own identifier is
// sent: it is the device the token belongs to.
func (c *Client) HomeUsers(ctx context.Context, serverToken string) (map[int64]string, error) {
	c.mu.Lock()
	known := c.home
	c.mu.Unlock()
	if known.ids != nil && time.Since(known.checked) < homeTTL {
		return known.ids, nil
	}
	ids, usernames, err := c.homeUsers(ctx, serverToken)
	if err != nil {
		if known.ids != nil && time.Since(known.checked) < staleTTL {
			slog.Warn("plex.tv cannot be asked; using the known Plex Home members", "err", err)
			return known.ids, nil
		}
		return nil, err
	}
	c.mu.Lock()
	c.home = homeCache{ids: ids, usernames: usernames, checked: time.Now()}
	c.mu.Unlock()
	return ids, nil
}

// HomeUsername is the plex.tv username of a Plex Home member, as last read by
// HomeUsers; empty when not known or for a managed user.
func (c *Client) HomeUsername(id int64) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.home.usernames[id]
}

func (c *Client) homeUsers(ctx context.Context, serverToken string) (ids, usernames map[int64]string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/api/v2/home/users", nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("X-Plex-Token", serverToken)
	req.Header.Set("X-Plex-Client-Identifier", c.MachineID)
	req.Header.Set("Accept", "application/json")
	resp, err := c.do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("plex.tv home users: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Users []struct {
			ID       int64  `json:"id"`
			Title    string `json:"title"`
			Username string `json:"username"`
		} `json:"users"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return nil, nil, err
	}
	ids, usernames = map[int64]string{}, map[int64]string{}
	for _, u := range body.Users {
		ids[u.ID] = u.Title
		if u.Username != "" {
			usernames[u.ID] = u.Username
		}
	}
	return ids, usernames, nil
}

type tokenCheck struct {
	userID  int64
	checked time.Time
}

// do sends req; errors leave out the address, which can hold a token.
func (c *Client) do(req *http.Request) (*http.Response, error) {
	resp, err := c.HTTP.Do(req)
	return resp, redact.Err(err)
}

func New(machineID, version, product string) *Client {
	return &Client{MachineID: machineID, Version: version, Product: product,
		HTTP: &http.Client{Timeout: 15 * time.Second}, tokens: map[string]tokenCheck{}}
}

func (c *Client) headers(req *http.Request) {
	req.Header.Set("X-Plex-Client-Identifier", c.MachineID)
	req.Header.Set("X-Plex-Product", c.Product)
	req.Header.Set("X-Plex-Version", c.Version)
	req.Header.Set("X-Plex-Provides", "server")
	req.Header.Set("X-Plex-Platform", "Linux")
	req.Header.Set("X-Plex-Device", "Linux")
	req.Header.Set("X-Plex-Device-Name", deviceName)
}

// Owner is the account a server was claimed by.
type Owner struct {
	ID       int64
	Username string
	Token    string
}

// ClaimToken asks plex.tv for a claim token (what plex.tv/claim shows) on
// behalf of a signed-in account, so setup needs no copy and paste. Only the
// token is sent: plex.tv applies other X-Plex-* headers to the device that
// owns the token.
func (c *Client) ClaimToken(ctx context.Context, userToken string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/api/claim/token.json", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("X-Plex-Token", userToken)
	req.Header.Set("Accept", "application/json")
	resp, err := c.do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("claim token: HTTP %d", resp.StatusCode)
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out); err != nil {
		return "", err
	}
	if !strings.HasPrefix(out.Token, "claim-") {
		return "", fmt.Errorf("claim token: unexpected reply")
	}
	return out.Token, nil
}

// Claim exchanges a plex.tv/claim token for the owner's server token.
func (c *Client) Claim(ctx context.Context, claimToken string) (*Owner, error) {
	u := "https://api.plex.tv/api/claim/exchange?token=" + url.QueryEscape(claimToken)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
	if err != nil {
		return nil, err
	}
	// The exact identity the official PMS Docker image claims with.
	req.Header.Set("X-Plex-Client-Identifier", c.MachineID)
	req.Header.Set("X-Plex-Product", c.Product)
	req.Header.Set("X-Plex-Version", "1.1")
	req.Header.Set("X-Plex-Provides", "server")
	req.Header.Set("X-Plex-Platform", "Linux")
	req.Header.Set("X-Plex-Platform-Version", "1.0")
	req.Header.Set("X-Plex-Device-Name", "PlexMediaServer")
	req.Header.Set("X-Plex-Device", "Linux")
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("claim exchange: HTTP %d", resp.StatusCode)
	}
	return parseClaimResponse(body)
}

// parseClaimResponse reads the claim/exchange reply. The server token is the
// <authentication-token> element, which is what the official PMS image keeps.
// The <user authenticationToken> attribute is an ordinary account token:
// plex.tv rejects it on server endpoints (error 1080) and never issues the
// server an accessToken, so Plex Web shows "Not authorized".
func parseClaimResponse(body []byte) (*Owner, error) {
	var user struct {
		ID          int64  `xml:"id,attr"`
		Username    string `xml:"username,attr"`
		ServerToken string `xml:"authentication-token"`
	}
	if err := xml.Unmarshal(body, &user); err != nil {
		return nil, fmt.Errorf("claim exchange: %w", err)
	}
	token := strings.TrimSpace(user.ServerToken)
	if token == "" {
		return nil, fmt.Errorf("claim exchange: no <authentication-token> in response (claim token expired?)")
	}
	return &Owner{ID: user.ID, Username: user.Username, Token: token}, nil
}

// CheckServerToken confirms plex.tv accepts token as a server token, using
// the endpoint a real PMS calls first after claiming.
func (c *Client) CheckServerToken(ctx context.Context, token string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://servers.plex.tv/api/v2/server/access_tokens", nil)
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
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("plex.tv does not accept the server token (HTTP %d)", resp.StatusCode)
	}
	return nil
}

// Publish tells plex.tv which URIs clients can reach this server on. With
// https, plex.tv also offers apps each address's secure plex.direct form.
func (c *Client) Publish(ctx context.Context, serverToken string, uris []string, https bool) error {
	q := url.Values{}
	for i, uri := range uris {
		q.Set(fmt.Sprintf("connections[%d][uri]", i), uri)
		q.Set(fmt.Sprintf("connections[%d][prefixLength]", i), "0")
	}
	q.Set("httpsEnabled", map[bool]string{true: "1", false: "0"}[https])
	q.Set("httpsRequired", "0")
	q.Set("dnsRebindingProtection", "0")
	u := apiBase + "/api/v2/devices/" + url.PathEscape(c.MachineID) + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u, nil)
	if err != nil {
		return err
	}
	c.headers(req)
	req.Header.Set("X-Plex-Token", serverToken)
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("publish connections: HTTP %d", resp.StatusCode)
	}
	return nil
}

// Section is a library as plex.tv knows it: Manage Library Access lists a
// server's registered sections and nothing else.
type Section struct {
	Key         int
	Type, Title string
	UUID        string
}

// RegisterServer sends the server info a PMS posts to servers.xml: one Server
// followed by its libraries as Directory siblings (as PMS 1.43 writes it).
// Until a freshly claimed token has been through this call, plex.tv rejects
// it on server endpoints (1080) and lists the server without an accessToken,
// so the Plex apps report "Not authorized". plex.tv answers 422 to some
// bodies even from a real PMS; the registration still takes effect, so 422
// is not an error.
func (c *Client) RegisterServer(ctx context.Context, serverToken, name string, port int) error {
	var sections []Section
	if c.Sections != nil {
		sections = c.Sections()
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<MediaContainer size="%d"><Server name="`, 1+len(sections))
	_ = xml.EscapeText(&b, []byte(name)) // a Builder does not fail
	fmt.Fprintf(&b, `" port="%d" machineIdentifier="%s" version="`, port, c.MachineID)
	_ = xml.EscapeText(&b, []byte(c.Version))
	b.WriteString(`"></Server>`)
	for _, sec := range sections {
		fmt.Fprintf(&b, `<Directory key="%d" type="`, sec.Key)
		_ = xml.EscapeText(&b, []byte(sec.Type))
		b.WriteString(`" title="`)
		_ = xml.EscapeText(&b, []byte(sec.Title))
		b.WriteString(`" uuid="`)
		_ = xml.EscapeText(&b, []byte(sec.UUID))
		b.WriteString(`" language="en-US"></Directory>`)
	}
	b.WriteString(`</MediaContainer>`)

	u := "https://servers.plex.tv/servers.xml?auth_token=" + url.QueryEscape(serverToken)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(b.String()))
	if err != nil {
		return err
	}
	c.headers(req)
	req.Header.Set("Content-Type", "application/xml")
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 && resp.StatusCode != http.StatusUnprocessableEntity {
		return fmt.Errorf("register server: HTTP %d", resp.StatusCode)
	}
	return nil
}

// KeepPublished registers the server and its connection URLs with plex.tv
// now and every publishEvery. current is read each time, and a send on wake
// republishes at once (after a settings change).
func (c *Client) KeepPublished(ctx context.Context, serverToken string, current func() (name string, port int, uris []string, https bool), wake <-chan struct{}) {
	for {
		name, port, uris, https := current()
		if err := c.RegisterServer(ctx, serverToken, name, port); err != nil {
			slog.Warn("plex.tv server registration failed", "err", err)
		}
		if err := c.Publish(ctx, serverToken, uris, https); err != nil {
			slog.Warn("plex.tv publish failed", "err", err)
		} else {
			slog.Info("published to plex.tv", "connections", uris, "secure", https)
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-time.After(publishEvery):
		}
	}
}

// UserID returns the plex.tv account a client token belongs to (0: none),
// cached. While plex.tv cannot be asked, a token it accepted within the last
// day still counts, so an outage does not stop what is playing.
func (c *Client) UserID(ctx context.Context, token string) (int64, error) {
	c.mu.Lock()
	known, ok := c.tokens[token]
	c.mu.Unlock()
	if ok && time.Since(known.checked) < tokenTTL {
		return known.userID, nil
	}
	id, err := c.userID(ctx, token)
	if err != nil {
		if known.userID != 0 && time.Since(known.checked) < staleTTL {
			return known.userID, nil
		}
		return 0, err
	}
	c.remember(token, id)
	return id, nil
}

func (c *Client) userID(ctx context.Context, token string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/api/v2/user", nil)
	if err != nil {
		return 0, err
	}
	// No X-Plex-* device headers: plex.tv applies them to the device that
	// owns the token, which here is the viewer's app, not this server.
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Token", token)
	resp, err := c.do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return 0, nil
	}
	if resp.StatusCode/100 != 2 {
		return 0, fmt.Errorf("plex.tv user lookup: HTTP %d", resp.StatusCode)
	}
	var u struct {
		ID json.Number `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
		return 0, err
	}
	return strconv.ParseInt(u.ID.String(), 10, 64)
}

// maxTokens bounds the cache: anyone who can reach the server can send made
// up tokens.
const maxTokens = 1000

func (c *Client) remember(token string, id int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.tokens) >= maxTokens {
		for t, tc := range c.tokens {
			if tc.userID == 0 || time.Since(tc.checked) > staleTTL {
				delete(c.tokens, t)
			}
		}
	}
	c.tokens[token] = tokenCheck{userID: id, checked: time.Now()}
}
