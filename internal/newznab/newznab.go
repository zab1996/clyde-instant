// Package newznab searches Newznab indexers (NZBGeek, NZBFinder, ...) and
// downloads the NZBs they list.
package newznab

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/budget"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/usenet"
)

var client = &http.Client{Timeout: 30 * time.Second}

// Result is one release an indexer offers.
type Result struct {
	Title   string
	Size    int64
	NZBURL  string // carries the API key; never log it
	Indexer string
	Grabs   int
	PubDate time.Time
}

type rss struct {
	XMLName xml.Name
	Code    string `xml:"code,attr"`
	Desc    string `xml:"description,attr"`
	// Limits is <newznab:apilimits apiCurrent apiMax apiOldestTime .../>,
	// which some indexers send with every answer, with or without the maximum.
	Limits *struct {
		APICurrent    string `xml:"apiCurrent,attr"`
		APIMax        string `xml:"apiMax,attr"`
		APIOldestTime string `xml:"apiOldestTime,attr"`
	} `xml:"channel>apilimits"`
	// Response is <newznab:response offset total/>: how many the search found,
	// which says whether the answer holds them all.
	Response *struct {
		Total string `xml:"total,attr"`
	} `xml:"channel>response"`
	Items []struct {
		Title     string `xml:"title"`
		Link      string `xml:"link"`
		PubDate   string `xml:"pubDate"`
		Enclosure struct {
			URL    string `xml:"url,attr"`
			Length int64  `xml:"length,attr"`
		} `xml:"enclosure"`
		Attrs []struct {
			Name  string `xml:"name,attr"`
			Value string `xml:"value,attr"`
		} `xml:"attr"`
	} `xml:"channel>item"`
}

func apiURL(ix config.Indexer, q url.Values) (string, error) {
	u, err := url.Parse(strings.TrimRight(ix.URL, "/"))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("indexer %s: bad URL", ix.Name)
	}
	if !strings.HasSuffix(u.Path, "/api") {
		u.Path += "/api"
	}
	q.Set("apikey", ix.APIKey)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Movie searches one indexer by IMDb id (tt1234567).
func Movie(ctx context.Context, ix config.Indexer, imdbID string) ([]Result, error) {
	id := strings.TrimPrefix(strings.ToLower(imdbID), "tt")
	u, err := apiURL(ix, url.Values{"t": {"movie"}, "imdbid": {id}, "extended": {"1"}, "limit": {"100"}})
	if err != nil {
		return nil, err
	}
	return search(ctx, ix, u)
}

// Episode searches one indexer for an episode (t=tvsearch, by IMDb and
// TVDB id when known). ep 0 searches the whole season, for packs.
func Episode(ctx context.Context, ix config.Indexer, imdbID string, tvdbID, season, ep int) ([]Result, error) {
	q := url.Values{"t": {"tvsearch"}, "season": {strconv.Itoa(season)}, "extended": {"1"}, "limit": {"100"}}
	if ep > 0 {
		q.Set("ep", strconv.Itoa(ep))
	}
	if imdbID != "" {
		q.Set("imdbid", strings.TrimPrefix(strings.ToLower(imdbID), "tt"))
	}
	if tvdbID > 0 {
		q.Set("tvdbid", strconv.Itoa(tvdbID))
	}
	u, err := apiURL(ix, q)
	if err != nil {
		return nil, err
	}
	return search(ctx, ix, u)
}

// Season searches one indexer for a whole season; complete reports that the
// answer holds every result the indexer has, so a search for one episode of
// it would find nothing more.
func Season(ctx context.Context, ix config.Indexer, imdbID string, tvdbID, season int) (rs []Result, complete bool, err error) {
	q := url.Values{"t": {"tvsearch"}, "season": {strconv.Itoa(season)}, "extended": {"1"}, "limit": {"100"}}
	if imdbID != "" {
		q.Set("imdbid", strings.TrimPrefix(strings.ToLower(imdbID), "tt"))
	}
	if tvdbID > 0 {
		q.Set("tvdbid", strconv.Itoa(tvdbID))
	}
	u, err := apiURL(ix, q)
	if err != nil {
		return nil, false, err
	}
	var total int
	rs, total, err = searchTotal(ctx, ix, u)
	return rs, err == nil && total >= 0 && total <= len(rs), err
}

// Search is a free-text search (t=search), for releases id searches miss.
func Search(ctx context.Context, ix config.Indexer, query string) ([]Result, error) {
	u, err := apiURL(ix, url.Values{"t": {"search"}, "q": {query}, "extended": {"1"}, "limit": {"100"}})
	if err != nil {
		return nil, err
	}
	return search(ctx, ix, u)
}

func search(ctx context.Context, ix config.Indexer, u string) ([]Result, error) {
	rs, _, err := searchTotal(ctx, ix, u)
	return rs, err
}

// searchTotal also returns how many results the indexer says it has; -1 when
// it does not say.
func searchTotal(ctx context.Context, ix config.Indexer, u string) ([]Result, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, -1, err
	}
	req.Header.Set("User-Agent", "Clyde Instant")
	resp, err := client.Do(req)
	if err != nil {
		if le := limited(err); le != nil {
			return nil, -1, le
		}
		// The error text holds the URL, and so the key.
		return nil, -1, fmt.Errorf("indexer %s: request failed", ix.Name)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, -1, err
	}
	if resp.StatusCode/100 != 2 {
		return nil, -1, fmt.Errorf("indexer %s: HTTP %d", ix.Name, resp.StatusCode)
	}
	rs, total, err := parse(ix.Name, body)
	if used, limit, reset, ok := apiLimits(body); ok {
		if s := budget.Default.Service(ServiceName(ix)); s != nil {
			s.Report(used, limit, reset)
		}
	}
	var ne *Error
	if errors.As(err, &ne) {
		if s := budget.Default.Service(ServiceName(ix)); s != nil {
			switch {
			case ne.QuotaReached():
				s.PauseUntilReset("indexer says its API limit is reached")
			case ne.BadKey():
				s.Pause(time.Now().Add(time.Hour), "indexer rejected the API key")
			}
		}
	}
	return rs, total, err
}

// apiLimits reads the usage an indexer reports in an answer. Its window is
// a rolling day: the oldest counted hit drops out 24 h after apiOldestTime.
func apiLimits(body []byte) (used, limit int, reset time.Time, ok bool) {
	var doc rss
	if xml.Unmarshal(body, &doc) != nil || doc.Limits == nil {
		return 0, 0, time.Time{}, false
	}
	used, err1 := strconv.Atoi(strings.TrimSpace(doc.Limits.APICurrent))
	if err1 != nil {
		return 0, 0, time.Time{}, false
	}
	limit, _ = strconv.Atoi(strings.TrimSpace(doc.Limits.APIMax)) // some leave it out
	limit = max(limit, 0)
	for _, layout := range []string{time.RFC1123Z, time.RFC1123, time.RFC3339, "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, strings.TrimSpace(doc.Limits.APIOldestTime)); err == nil {
			reset = t.Add(24 * time.Hour)
			break
		}
	}
	return used, limit, reset, true
}

// ServiceName is the indexer's name in the request budget.
func ServiceName(ix config.Indexer) string { return "Indexer " + ix.Name }

// Error is a Newznab <error code=".." description=".."/> answer.
type Error struct {
	Indexer, Code, Desc string
}

func (e *Error) Error() string {
	return fmt.Sprintf("indexer %s: error %s: %s", e.Indexer, e.Code, e.Desc)
}

// QuotaReached: 500 request limit, 501 download limit, and 429 which some
// indexers use; others only say so in the text.
func (e *Error) QuotaReached() bool {
	switch e.Code {
	case "429", "500", "501":
		return true
	}
	return strings.Contains(strings.ToLower(e.Desc), "limit")
}

// BadKey: 100 incorrect user credentials, 101 account suspended, 102 no
// API access.
func (e *Error) BadKey() bool { return e.Code == "100" || e.Code == "101" || e.Code == "102" }

// limited returns the request budget's refusal inside err, if any; it holds
// no URL, so it is safe to show.
func limited(err error) error {
	var le *budget.LimitedError
	if errors.As(err, &le) {
		return le
	}
	return nil
}

func parse(indexer string, body []byte) ([]Result, int, error) {
	var doc rss
	if err := xml.Unmarshal(body, &doc); err != nil {
		return nil, -1, fmt.Errorf("indexer %s: not a Newznab answer", indexer)
	}
	if doc.XMLName.Local == "error" {
		return nil, -1, &Error{Indexer: indexer, Code: doc.Code, Desc: doc.Desc}
	}
	total := -1
	if doc.Response != nil {
		if n, err := strconv.Atoi(strings.TrimSpace(doc.Response.Total)); err == nil {
			total = n
		}
	}
	var out []Result
	for _, it := range doc.Items {
		r := Result{Title: strings.TrimSpace(it.Title), Size: it.Enclosure.Length, NZBURL: it.Enclosure.URL, Indexer: indexer}
		if r.NZBURL == "" {
			r.NZBURL = it.Link
		}
		for _, a := range it.Attrs {
			switch a.Name {
			case "size":
				if n, err := strconv.ParseInt(a.Value, 10, 64); err == nil && n > 0 {
					r.Size = n
				}
			case "grabs":
				r.Grabs, _ = strconv.Atoi(a.Value)
			}
		}
		if t, err := time.Parse(time.RFC1123Z, it.PubDate); err == nil {
			r.PubDate = t
		}
		if r.Title != "" && r.NZBURL != "" {
			out = append(out, r)
		}
	}
	return out, total, nil
}

// NZB downloads and parses a result's NZB.
func NZB(ctx context.Context, r Result) (*usenet.NZB, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.NZBURL, nil)
	if err != nil {
		return nil, fmt.Errorf("nzb %s: bad link", r.Title)
	}
	req.Header.Set("User-Agent", "Clyde Instant")
	resp, err := client.Do(req)
	if err != nil {
		if le := limited(err); le != nil {
			return nil, le
		}
		return nil, fmt.Errorf("nzb %s from %s: request failed", r.Title, r.Indexer)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("nzb %s from %s: HTTP %d", r.Title, r.Indexer, resp.StatusCode)
	}
	return usenet.ParseNZB(io.LimitReader(resp.Body, 64<<20))
}
