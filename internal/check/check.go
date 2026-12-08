// Package check tests credentials and servers before they are saved: the
// setup wizard's and Settings' Test buttons. Each check answers with a short
// line a person can read ("Signed in as ...") or an error saying what failed.
package check

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/redact"
	"github.com/zab1996/clyde-instant/internal/tmdb"
)

const timeout = 15 * time.Second

var client = &http.Client{Timeout: timeout}

// Key tests an API key by name: tmdb, tvdb, realdebrid, torbox.
func Key(ctx context.Context, name, key string) (string, error) {
	if strings.TrimSpace(key) == "" {
		return "", errors.New("no key entered")
	}
	switch name {
	case "tmdb":
		return checkTMDB(ctx, key)
	case "tvdb":
		return checkTVDB(ctx, key)
	case "realdebrid":
		return checkRealDebrid(ctx, key)
	case "torbox":
		return checkTorBox(ctx, key)
	}
	return "", fmt.Errorf("no test for %q", name)
}

func checkTMDB(ctx context.Context, key string) (string, error) {
	m, err := tmdb.New(key).Movie(ctx, 603)
	if err != nil {
		return "", err
	}
	return "TMDB answers (looked up " + m.Title + ")", nil
}

func checkTVDB(ctx context.Context, key string) (string, error) {
	body, _ := json.Marshal(map[string]string{"apikey": key})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api4.thetvdb.com/v4/login", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	var out struct {
		Status string `json:"status"`
		Data   struct {
			Token string `json:"token"`
		} `json:"data"`
		Message string `json:"message"`
	}
	if err := doJSON(req, &out); err != nil {
		return "", err
	}
	if out.Data.Token == "" {
		return "", fmt.Errorf("TVDB refused the key: %s", out.Message)
	}
	return "TVDB key accepted", nil
}

func checkRealDebrid(ctx context.Context, key string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.real-debrid.com/rest/1.0/user", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	var u struct {
		Username   string `json:"username"`
		Type       string `json:"type"`
		Expiration string `json:"expiration"`
	}
	if err := doJSON(req, &u); err != nil {
		return "", err
	}
	msg := "Signed in as " + u.Username + " (" + u.Type
	if len(u.Expiration) >= 10 && u.Type == "premium" {
		msg += " until " + u.Expiration[:10]
	}
	return msg + ")", nil
}

func checkTorBox(ctx context.Context, key string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.torbox.app/v1/api/user/me", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	var out struct {
		Success bool   `json:"success"`
		Detail  string `json:"detail"`
		Data    struct {
			Email          string `json:"email"`
			Plan           int    `json:"plan"`
			PremiumExpires string `json:"premium_expires_at"`
		} `json:"data"`
	}
	if err := doJSON(req, &out); err != nil {
		return "", err
	}
	if !out.Success {
		return "", fmt.Errorf("TorBox refused the key: %s", out.Detail)
	}
	msg := "Signed in as " + out.Data.Email
	if len(out.Data.PremiumExpires) >= 10 {
		msg += " (paid until " + out.Data.PremiumExpires[:10] + ")"
	}
	return msg, nil
}

// doJSON sends req and decodes a 2xx JSON answer into v.
func doJSON(req *http.Request, v any) error {
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return redact.Err(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return errors.New("the key was refused (HTTP " + strconv.Itoa(resp.StatusCode) + ")")
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.Unmarshal(body, v)
}

// OpenSubtitles checks the API key and, when a username is given, signs in
// and reports the daily download allowance.
func OpenSubtitles(ctx context.Context, o config.Subtitles) (string, error) {
	key := o.OpenSubtitlesKey()
	if key == "" {
		return "", errors.New("no API key entered")
	}
	const base = "https://api.opensubtitles.com/api/v1"
	if o.Username == "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/infos/formats", nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Api-Key", key)
		req.Header.Set("User-Agent", "Clyde Instant v0.1")
		var out map[string]any
		if err := doJSON(req, &out); err != nil {
			return "", err
		}
		return "API key accepted (add your login for a higher daily limit)", nil
	}
	body, _ := json.Marshal(map[string]string{"username": o.Username, "password": o.Password})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/login", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Api-Key", key)
	req.Header.Set("User-Agent", "Clyde Instant v0.1")
	req.Header.Set("Content-Type", "application/json")
	var out struct {
		Token string `json:"token"`
		User  struct {
			AllowedDownloads int    `json:"allowed_downloads"`
			Level            string `json:"level"`
			VIP              bool   `json:"vip"`
		} `json:"user"`
		Message string `json:"message"`
	}
	if err := doJSON(req, &out); err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", fmt.Errorf("sign-in refused: %s", out.Message)
	}
	return fmt.Sprintf("Signed in as %s (%s, %d downloads a day)", o.Username, out.User.Level, out.User.AllowedDownloads), nil
}

// Usenet connects to a provider and signs in, the way streaming will.
func Usenet(ctx context.Context, p config.UsenetProvider) (string, error) {
	if strings.ContainsAny(p.Username+p.Password, "\r\n") {
		return "", errors.New("username or password contains a line break")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	addr := net.JoinHostPort(p.Host, strconv.Itoa(p.Port))
	d := &net.Dialer{}
	var conn net.Conn
	var err error
	if p.TLS {
		conn, err = (&tls.Dialer{NetDialer: d, Config: &tls.Config{ServerName: p.Host}}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return "", fmt.Errorf("cannot connect to %s: %w", addr, err)
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	tp := textproto.NewConn(conn)
	if _, _, err := tp.ReadCodeLine(20); err != nil { // 200 or 201
		return "", fmt.Errorf("unexpected greeting: %w", err)
	}
	if p.Username != "" {
		if err := tp.PrintfLine("AUTHINFO USER %s", p.Username); err != nil {
			return "", err
		}
		code, msg, err := tp.ReadCodeLine(0)
		if err != nil {
			return "", err
		}
		if code == 381 {
			if err := tp.PrintfLine("AUTHINFO PASS %s", p.Password); err != nil {
				return "", err
			}
			code, msg, err = tp.ReadCodeLine(0)
			if err != nil {
				return "", err
			}
		}
		if code != 281 {
			return "", fmt.Errorf("sign-in refused: %d %s", code, msg)
		}
	}
	_ = tp.PrintfLine("QUIT")
	return "Connected and signed in to " + addr, nil
}

// Newznab asks an indexer for its capabilities, which needs a valid key.
func Newznab(ctx context.Context, ix config.Indexer) (string, error) {
	u, err := url.Parse(strings.TrimRight(ix.URL, "/"))
	if err != nil || u.Host == "" {
		return "", errors.New("not a URL")
	}
	if !strings.HasSuffix(u.Path, "/api") {
		u.Path += "/api"
	}
	u.RawQuery = url.Values{"t": {"caps"}, "apikey": {ix.APIKey}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", redact.Err(err) // the address holds the key
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var caps struct {
		XMLName xml.Name
		Code    string `xml:"code,attr"`
		Desc    string `xml:"description,attr"`
		Server  struct {
			Title string `xml:"title,attr"`
		} `xml:"server"`
	}
	if err := xml.NewDecoder(bufio.NewReader(bytes.NewReader(body))).Decode(&caps); err != nil {
		return "", fmt.Errorf("HTTP %d, not a Newznab answer", resp.StatusCode)
	}
	if caps.XMLName.Local == "error" {
		return "", fmt.Errorf("indexer error %s: %s", caps.Code, caps.Desc)
	}
	// Caps is often public, so make sure the key works for searching too.
	q := *u
	q.RawQuery = url.Values{"t": {"search"}, "q": {"test"}, "limit": {"1"}, "apikey": {ix.APIKey}}.Encode()
	if req, err = http.NewRequestWithContext(ctx, http.MethodGet, q.String(), nil); err == nil {
		if r2, err := client.Do(req); err == nil {
			b2, _ := io.ReadAll(io.LimitReader(r2.Body, 1<<20))
			r2.Body.Close()
			var e struct {
				XMLName xml.Name
				Code    string `xml:"code,attr"`
				Desc    string `xml:"description,attr"`
			}
			if xml.Unmarshal(b2, &e) == nil && e.XMLName.Local == "error" {
				return "", fmt.Errorf("search refused, error %s: %s", e.Code, e.Desc)
			}
		}
	}
	name := caps.Server.Title
	if name == "" {
		name = u.Host
	}
	return name + " answers and accepts the key", nil
}
