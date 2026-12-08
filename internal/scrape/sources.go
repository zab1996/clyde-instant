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
	"strconv"
	"strings"
	"time"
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
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := sourceHTTP.Do(req)
	if err != nil {
		return redactErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(out)
}

// redactErr drops URLs from errors: Stremio add-on and Jackett URLs carry
// keys and debrid tokens.
func redactErr(err error) error {
	msg := err.Error()
	if i := strings.Index(msg, "http"); i >= 0 {
		end := strings.IndexAny(msg[i:], " \"")
		if end < 0 {
			end = len(msg) - i
		}
		msg = msg[:i] + "<url>" + msg[i+end:]
	}
	return fmt.Errorf("%s", msg)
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

// --- Torrentio ---------------------------------------------------------------

// TorrentioSource is Torrentio as a configured scraper (also used for
// anime by Kitsu id).
type TorrentioSource struct{ *Client }

func (t TorrentioSource) Name() string { return t.Instance }

func (t TorrentioSource) Search(ctx context.Context, q Query) ([]Result, error) {
	var rs []Result
	var err error
	if q.IsEpisode() {
		rs, err = t.Episode(ctx, q.IMDbID, q.Season, q.Episode)
	} else {
		rs, err = t.Movie(ctx, q.IMDbID)
	}
	for i := range rs {
		rs[i].ScraperType = "Torrentio"
	}
	return rs, err
}

// --- Stremio add-ons (Comet, MediaFusion, AIOStreams, ...) -------------------

// Stremio is any Stremio stream add-on: its manifest URL (with whatever
// configuration it carries) is enough. Results need an info hash, found in
// infoHash, a /playback/<hash>/ link (Comet with debrid) or the bingeGroup.
type Stremio struct {
	Instance string
	Base     string // manifest URL without /manifest.json
	Type     string // label for results, e.g. "Comet"
}

// StremioBase turns a pasted manifest or stremio:// URL into the add-on's base.
func StremioBase(u string) string {
	u = strings.TrimSpace(u)
	if strings.HasPrefix(strings.ToLower(u), "stremio://") {
		u = "https://" + u[len("stremio://"):]
	}
	u = strings.TrimSuffix(strings.TrimSuffix(u, "/"), "/manifest.json")
	return strings.TrimSuffix(u, "/")
}

func (s *Stremio) Name() string { return s.Instance }

func (s *Stremio) Search(ctx context.Context, q Query) ([]Result, error) {
	path := "/stream/movie/" + url.PathEscape(q.IMDbID) + ".json"
	if q.IsEpisode() {
		path = fmt.Sprintf("/stream/series/%s:%d:%d.json", url.PathEscape(q.IMDbID), q.Season, q.Episode)
	}
	var body struct {
		Streams []json.RawMessage `json:"streams"`
	}
	if err := getJSON(ctx, StremioBase(s.Base)+path, nil, &body); err != nil {
		return nil, fmt.Errorf("%s: %w", s.Instance, err)
	}
	return parseStremio(body.Streams, s.Instance, s.Type), nil
}

var (
	playbackRe    = regexp.MustCompile(`/playback/([0-9A-Za-z]{32,40})/(\d+)/`)
	bingeHashRe   = regexp.MustCompile(`\|([0-9A-Za-z]{32,40})$`)
	stremioSizeRe = regexp.MustCompile(`(?i)(?:💾|Size:)\s*([\d.]+)\s*([KMGT]?i?B)\b`)
	stremioSeedRe = regexp.MustCompile(`👤\s*(\d+)`)
	stremioSiteRe = regexp.MustCompile(`(?:🔎|⚙️|Source:)\s*(.+)$`)
)

type stremioStream struct {
	Name, Title, Description, URL, InfoHash string
	FileIdx                                 *int
	BehaviorHints                           struct {
		Filename   string  `json:"filename"`
		BingeGroup string  `json:"bingeGroup"`
		VideoSize  float64 `json:"videoSize"`
	} `json:"behaviorHints"`
}

func parseStremio(raw []json.RawMessage, instance, typ string) []Result {
	var out []Result
	seen := map[string]bool{}
	for _, r := range raw {
		var st stremioStream
		if json.Unmarshal(r, &st) != nil {
			continue
		}
		hash, idx := NormalizeHash(st.InfoHash), st.FileIdx
		if hash == "" {
			if m := playbackRe.FindStringSubmatch(st.URL); m != nil {
				hash = NormalizeHash(m[1])
				if n, err := strconv.Atoi(m[2]); err == nil {
					idx = &n
				}
			}
		}
		if hash == "" {
			if m := bingeHashRe.FindStringSubmatch(st.BehaviorHints.BingeGroup); m != nil {
				hash = NormalizeHash(m[1])
			}
		}
		if hash == "" {
			continue
		}
		key := hash
		if idx != nil {
			key += "/" + strconv.Itoa(*idx)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		desc := st.Description
		if desc == "" {
			desc = st.Title
		}
		lines := strings.Split(desc, "\n")
		title := ""
		for _, l := range lines {
			if l = strings.TrimSpace(l); strings.HasPrefix(l, "📄") {
				title = strings.TrimSpace(strings.TrimPrefix(l, "📄"))
				break
			}
		}
		if title == "" {
			title = strings.TrimSpace(st.BehaviorHints.Filename)
		}
		if title == "" && len(lines) > 0 {
			title = strings.TrimSpace(lines[0])
		}
		if title == "" {
			continue
		}
		size := 0.0
		if st.BehaviorHints.VideoSize > 0 {
			size = gb(st.BehaviorHints.VideoSize)
		}
		seeders, site := 0, ""
		for _, l := range lines {
			l = strings.TrimSpace(l)
			if size == 0 {
				if m := stremioSizeRe.FindStringSubmatch(l); m != nil {
					v, _ := strconv.ParseFloat(m[1], 64)
					switch strings.ToUpper(m[2])[0] {
					case 'T':
						v *= 1024
					case 'M':
						v /= 1024
					case 'K':
						v /= 1024 * 1024
					case 'B':
						v /= 1 << 30
					}
					size = math.Round(v*100) / 100
				}
			}
			if m := stremioSeedRe.FindStringSubmatch(l); m != nil {
				seeders, _ = strconv.Atoi(m[1])
			}
			if m := stremioSiteRe.FindStringSubmatch(l); m != nil {
				site = strings.TrimSpace(m[1])
				if i := strings.LastIndex(site, "|"); i >= 0 {
					site = strings.TrimSpace(site[i+1:])
				}
			}
		}
		src := instance
		if site != "" {
			src += " - " + site
		}
		out = append(out, Result{Title: title, SizeGB: size, Source: src, Indexer: site, InfoHash: hash, FileIdx: idx,
			Magnet: "magnet:?xt=urn:btih:" + hash, Seeders: seeders, Filename: st.BehaviorHints.Filename,
			BingeGroup: st.BehaviorHints.BingeGroup, ScraperType: typ})
	}
	return out
}

// --- Zilean ------------------------------------------------------------------

// Zilean searches a Zilean instance (DMM's hash lists: what debrid users
// have cached) by title, year, season and episode.
type Zilean struct{ Instance, URL string }

func (z *Zilean) Name() string { return z.Instance }

func (z *Zilean) Search(ctx context.Context, q Query) ([]Result, error) {
	v := url.Values{"Query": {q.Title}}
	if q.IsEpisode() {
		v.Set("Season", strconv.Itoa(q.Season))
		if q.Episode > 0 {
			v.Set("Episode", strconv.Itoa(q.Episode))
		}
	} else if q.Year > 0 {
		v.Set("Year", strconv.Itoa(q.Year))
	}
	var items []struct {
		RawTitle string          `json:"raw_title"`
		Size     json.RawMessage `json:"size"`
		InfoHash string          `json:"info_hash"`
	}
	if err := getJSON(ctx, strings.TrimRight(z.URL, "/")+"/dmm/filtered?"+v.Encode(), nil, &items); err != nil {
		return nil, fmt.Errorf("%s: %w", z.Instance, err)
	}
	var out []Result
	for _, it := range items {
		h := NormalizeHash(it.InfoHash)
		if h == "" || it.RawTitle == "" {
			continue
		}
		bytes, _ := strconv.ParseFloat(strings.Trim(string(it.Size), `"`), 64)
		out = append(out, Result{Title: it.RawTitle, SizeGB: gb(bytes), Source: z.Instance, InfoHash: h,
			Magnet: "magnet:?xt=urn:btih:" + h, ScraperType: "Zilean"})
	}
	return out, nil
}

// --- Jackett -----------------------------------------------------------------

// Jackett searches every indexer of a Jackett instance by text, as Clyde
// does. Results with only a .torrent link keep it (TorrentURL); its hash is
// fetched only when the release is about to be tried.
type Jackett struct{ Instance, URL, APIKey string }

func (j *Jackett) Name() string { return j.Instance }

func (j *Jackett) Search(ctx context.Context, q Query) ([]Result, error) {
	queries := []string{strings.TrimSpace(fmt.Sprintf("%s %d", q.Title, q.Year))}
	if q.IsEpisode() {
		queries = []string{fmt.Sprintf("%s S%02dE%02d", q.Title, q.Season, q.Episode), fmt.Sprintf("%s S%02d", q.Title, q.Season)}
	}
	var out []Result
	seen := map[string]bool{}
	var firstErr error
	for _, query := range queries {
		v := url.Values{"apikey": {j.APIKey}, "Query": {query}}
		var body struct {
			Results []struct {
				Title     string  `json:"Title"`
				Size      float64 `json:"Size"`
				Seeders   int     `json:"Seeders"`
				Tracker   string  `json:"Tracker"`
				MagnetURI string  `json:"MagnetUri"`
				InfoHash  string  `json:"InfoHash"`
				Link      string  `json:"Link"`
			} `json:"Results"`
		}
		if err := getJSON(ctx, strings.TrimRight(j.URL, "/")+"/api/v2.0/indexers/all/results?"+v.Encode(), nil, &body); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", j.Instance, err)
			}
			continue
		}
		for _, r := range body.Results {
			h := NormalizeHash(r.InfoHash)
			if h == "" {
				h = hashFromMagnet(r.MagnetURI)
			}
			if h == "" && strings.HasPrefix(strings.ToLower(r.MagnetURI), "magnet:") {
				continue // a magnet without a usable hash
			}
			key := h
			if key == "" {
				key = r.Link // the hash comes later, from the .torrent
			}
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			src := j.Instance
			if r.Tracker != "" {
				src += " - " + r.Tracker
			}
			res := Result{Title: r.Title, SizeGB: gb(r.Size), Source: src, Indexer: r.Tracker, Seeders: r.Seeders,
				InfoHash: h, ScraperType: "Jackett"}
			if h != "" {
				res.Magnet = "magnet:?xt=urn:btih:" + h
			} else {
				res.TorrentURL = r.Link
			}
			out = append(out, res)
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// --- Nyaa --------------------------------------------------------------------

// NyaaSource is nyaa.si as a configured scraper. It answers anime searches
// only (the resolver asks it by absolute episode number), so Search is empty.
type NyaaSource struct {
	*Client
	Instance string
}

func (n NyaaSource) Name() string                                    { return n.Instance }
func (n NyaaSource) Search(context.Context, Query) ([]Result, error) { return nil, nil }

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

// StremioType labels an add-on by what it is (Comet, MediaFusion, ...).
func StremioType(name, rawURL string) string {
	n := strings.ToLower(name + " " + rawURL)
	for _, t := range [][2]string{{"comet", "Comet"}, {"mediafusion", "MediaFusion"}, {"aiostreams", "AIOStreams"}, {"torrentio", "Torrentio"}} {
		if strings.Contains(n, t[0]) {
			return t[1]
		}
	}
	return "Stremio"
}
