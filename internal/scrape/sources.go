package scrape

import (
	"context"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/redact"
)

// Query is what a scraper is asked for.
type Query struct {
	IMDbID          string
	Title           string // film or show
	Year            int
	Season, Episode int // 0 for films
}

func (q Query) IsEpisode() bool { return q.Season > 0 || q.Episode > 0 }

// Source is one configured scraper. Name is its instance name (Clyde's
// "Zilean_1"), which Version scraper priorities refer to.
type Source interface {
	Name() string
	Search(ctx context.Context, q Query) ([]Result, error)
}

var sourceHTTP = &http.Client{Timeout: 25 * time.Second}

func getJSON(ctx context.Context, u string, hdr map[string]string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return redact.Err(err)
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := sourceHTTP.Do(req)
	if err != nil {
		return redact.Err(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out)
}

// NormalizeHash returns a lower-case 40-char hex info hash (converting a
// 32-char base32 one), or "".
func NormalizeHash(h string) string {
	h = strings.TrimSpace(h)
	switch len(h) {
	case 40:
		if _, err := hex.DecodeString(h); err == nil {
			return strings.ToLower(h)
		}
	case 32:
		if b, err := base32.StdEncoding.DecodeString(strings.ToUpper(h)); err == nil {
			return hex.EncodeToString(b)
		}
	}
	return ""
}

var btihRe = regexp.MustCompile(`(?i)xt=urn:btih:([0-9a-z]{32,40})`)

func hashFromMagnet(m string) string {
	if x := btihRe.FindStringSubmatch(m); x != nil {
		return NormalizeHash(x[1])
	}
	return ""
}

func gb(bytes float64) float64 { return math.Round(bytes/(1<<30)*100) / 100 }

// FromConfig makes the scraper a settings entry describes; nil for an
// unknown kind. name is used when the entry has none.
func FromConfig(typ, name, rawURL, apiKey string) Source {
	if name == "" {
		name = typ
	}
	switch typ {
	case "torrentio":
		c := NewTorrentio()
		c.Instance = name
		if rawURL != "" {
			if u, err := url.Parse(StremioBase(rawURL)); err == nil && u.Host != "" {
				c.BaseURL = u.Scheme + "://" + u.Host
				if opts := strings.Trim(u.Path, "/"); opts != "" {
					c.Opts = opts
				}
			}
		}
		return TorrentioSource{Client: c}
	case "stremio":
		return &Stremio{Instance: name, Base: rawURL, Type: StremioType(name, rawURL)}
	case "zilean":
		return &Zilean{Instance: name, URL: rawURL}
	case "jackett":
		return &Jackett{Instance: name, URL: rawURL, APIKey: apiKey}
	case "nyaa":
		return NyaaSource{Client: NewTorrentio(), Instance: name}
	}
	return nil
}
