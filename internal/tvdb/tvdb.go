// Package tvdb asks TheTVDB when a series airs: its usual air time and the
// country of its network, which TMDB does not have.
package tvdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // the zones below, also where the system has none

	"github.com/zab1996/clyde-instant/internal/redact"
)

const base = "https://api4.thetvdb.com/v4"

// Client is a TheTVDB API client. It is safe for concurrent use.
type Client struct {
	Key  func() string // the API key in use; "" turns lookups off
	HTTP *http.Client
	URL  string // default https://api4.thetvdb.com/v4

	mu       sync.Mutex
	token    string
	tokenKey string
	tokenAt  time.Time
	airs     map[int]cachedAirs
}

type cachedAirs struct {
	a  Airs
	at time.Time
}

// Airs is when a series' episodes come out.
type Airs struct {
	Clock   string         // "21:00" in Zone; "" when TheTVDB has none
	Zone    *time.Location // nil when the country is not known
	Country string
	Unknown bool // TheTVDB has no such series, or cannot be asked
}

// At is when an episode dated day (YYYY-MM-DD) airs; ok is false when that
// cannot be told, and only the day is known.
func (a Airs) At(day string) (time.Time, bool) {
	if a.Clock == "" || a.Zone == nil {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("2006-01-02 15:04", day+" "+a.Clock, a.Zone)
	return t, err == nil
}

// airsTTL is how long a series' air time is kept; failedTTL after an error.
const (
	airsTTL   = 24 * time.Hour
	failedTTL = 30 * time.Minute
	tokenTTL  = 24 * time.Hour // TheTVDB's tokens last a month
)

// New returns a client that reads its key from key.
func New(key func() string) *Client {
	return &Client{Key: key, HTTP: &http.Client{Timeout: 15 * time.Second}, airs: map[int]cachedAirs{}}
}

func (c *Client) url() string {
	if c.URL != "" {
		return c.URL
	}
	return base
}

// Airs returns when series id airs. Errors are kept for a while and reported as
// Unknown: a missing air time only means the day is used.
func (c *Client) Airs(ctx context.Context, id int) Airs {
	if id <= 0 || c.Key == nil || c.Key() == "" {
		return Airs{Unknown: true}
	}
	c.mu.Lock()
	if x, ok := c.airs[id]; ok && time.Since(x.at) < airsTTL {
		c.mu.Unlock()
		return x.a
	}
	c.mu.Unlock()
	a, err := c.fetch(ctx, id)
	at := time.Now()
	if err != nil {
		a, at = Airs{Unknown: true}, at.Add(failedTTL-airsTTL)
	}
	c.mu.Lock()
	if len(c.airs) > 5000 {
		clear(c.airs)
	}
	c.airs[id] = cachedAirs{a, at}
	c.mu.Unlock()
	return a
}

func (c *Client) fetch(ctx context.Context, id int) (Airs, error) {
	var out struct {
		Data struct {
			AirsTime        string `json:"airsTime"`
			OriginalCountry string `json:"originalCountry"`
			OriginalNetwork *struct {
				Country string `json:"country"`
			} `json:"originalNetwork"`
		} `json:"data"`
	}
	if err := c.get(ctx, "/series/"+strconv.Itoa(id)+"/extended?short=true", &out); err != nil {
		return Airs{}, err
	}
	d := out.Data
	country := d.OriginalCountry
	if d.OriginalNetwork != nil && d.OriginalNetwork.Country != "" {
		country = d.OriginalNetwork.Country
	}
	a := Airs{Clock: clock(d.AirsTime), Country: strings.ToLower(country)}
	if name, ok := zones[a.Country]; ok {
		a.Zone, _ = time.LoadLocation(name)
	}
	return a, nil
}

// clock reads "21:00", "9:00 PM" or "21:00:00" as "21:00"; "" otherwise.
func clock(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	for _, layout := range []string{"15:04", "15:04:05", "3:04 PM", "3:04PM", "3 PM"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format("15:04")
		}
	}
	return ""
}

var errUnauthorized = errors.New("tvdb: key refused")

func (c *Client) get(ctx context.Context, path string, v any) error {
	for try := 0; ; try++ {
		tok, err := c.session(ctx)
		if err != nil {
			return err
		}
		err = c.do(ctx, http.MethodGet, path, tok, nil, v)
		if errors.Is(err, errUnauthorized) && try == 0 {
			c.mu.Lock()
			c.token = "" // the token ended: sign in again, once
			c.mu.Unlock()
			continue
		}
		return err
	}
}

func (c *Client) session(ctx context.Context) (string, error) {
	key := c.Key()
	c.mu.Lock()
	if c.token != "" && c.tokenKey == key && time.Since(c.tokenAt) < tokenTTL {
		defer c.mu.Unlock()
		return c.token, nil
	}
	c.mu.Unlock()
	var out struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodPost, "/login", "", map[string]string{"apikey": key}, &out); err != nil {
		return "", err
	}
	if out.Data.Token == "" {
		return "", errUnauthorized
	}
	c.mu.Lock()
	c.token, c.tokenKey, c.tokenAt = out.Data.Token, key, time.Now()
	c.mu.Unlock()
	return out.Data.Token, nil
}

func (c *Client) do(ctx context.Context, method, path, token string, body, v any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url()+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("tvdb: %w", redact.Err(err))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return errUnauthorized
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("tvdb %s: HTTP %d", path, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(v)
}

// zones is the time zone a country's networks publish their schedule in:
// for a country with several, the one releases follow (US: Eastern).
var zones = map[string]string{
	"usa": "America/New_York", "can": "America/Toronto", "mex": "America/Mexico_City", "bra": "America/Sao_Paulo",
	"arg": "America/Argentina/Buenos_Aires", "col": "America/Bogota", "chl": "America/Santiago",
	"gbr": "Europe/London", "irl": "Europe/Dublin", "fra": "Europe/Paris", "deu": "Europe/Berlin", "esp": "Europe/Madrid",
	"ita": "Europe/Rome", "nld": "Europe/Amsterdam", "bel": "Europe/Brussels", "che": "Europe/Zurich", "aut": "Europe/Vienna",
	"swe": "Europe/Stockholm", "nor": "Europe/Oslo", "dnk": "Europe/Copenhagen", "fin": "Europe/Helsinki", "isl": "Atlantic/Reykjavik",
	"pol": "Europe/Warsaw", "cze": "Europe/Prague", "prt": "Europe/Lisbon", "grc": "Europe/Athens", "tur": "Europe/Istanbul",
	"rus": "Europe/Moscow", "ukr": "Europe/Kyiv", "isr": "Asia/Jerusalem", "zaf": "Africa/Johannesburg", "egy": "Africa/Cairo",
	"ind": "Asia/Kolkata", "jpn": "Asia/Tokyo", "kor": "Asia/Seoul", "chn": "Asia/Shanghai", "twn": "Asia/Taipei",
	"hkg": "Asia/Hong_Kong", "tha": "Asia/Bangkok", "phl": "Asia/Manila", "idn": "Asia/Jakarta", "sgp": "Asia/Singapore",
	"aus": "Australia/Sydney", "nzl": "Pacific/Auckland",
}

// Episode is one episode in TheTVDB's default (aired) order.
type Episode struct {
	Season, Number int
	Aired          string // YYYY-MM-DD, "" when unknown
}

// Episodes lists a series' episodes in TheTVDB's default order, specials
// included (season 0). It needs a key; nil without one.
func (c *Client) Episodes(ctx context.Context, id int) ([]Episode, error) {
	if id <= 0 || c.Key == nil || c.Key() == "" {
		return nil, nil
	}
	var out []Episode
	for page := 0; page < 50; page++ {
		var resp struct {
			Data struct {
				Episodes []struct {
					SeasonNumber int    `json:"seasonNumber"`
					Number       int    `json:"number"`
					Aired        string `json:"aired"`
				} `json:"episodes"`
			} `json:"data"`
			Links struct {
				Next *string `json:"next"`
			} `json:"links"`
		}
		path := "/series/" + strconv.Itoa(id) + "/episodes/default?page=" + strconv.Itoa(page)
		if err := c.get(ctx, path, &resp); err != nil {
			return nil, err
		}
		for _, e := range resp.Data.Episodes {
			out = append(out, Episode{Season: e.SeasonNumber, Number: e.Number, Aired: e.Aired})
		}
		if resp.Links.Next == nil || *resp.Links.Next == "" || len(resp.Data.Episodes) == 0 {
			break
		}
	}
	return out, nil
}
