// Package scrape finds releases for a title. Torrentio results are parsed
// the way cli_debrid's scraper/torrentio.py parses them, so the ranking
// port sees the same input.
package scrape

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dlclark/regexp2"

	"github.com/zab1996/clyde-instant/internal/redact"
)

const (
	TorrentioURL  = "https://torrentio.strem.fun"
	TorrentioOpts = "sort=qualitysize|qualityfilter=480p,scr,cam" // cli_debrid's DEFAULT_OPTS
	userAgent     = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
)

// Result is one Torrentio stream as cli_debrid's parse_results builds it.
type Result struct {
	Title    string
	SizeGB   float64 // rounded to 2 decimals
	Source   string  // "Torrentio - <site>"
	Indexer  string
	Magnet   string
	Seeders  int
	InfoHash string
	FileIdx  *int
	// NZBURL is set for Usenet results (Newznab) instead of a magnet.
	NZBURL string
	// Season/Episode are the episode wanted (0 for movies), so the file
	// inside a pack can be picked.
	Season, Episode int
	Absolute        int // anime: episode counted from the start of the show
	// Filename and BingeGroup come from behaviorHints. cli_debrid does not
	// hand them to its filter/ranker for Torrentio results (they end up in a
	// parsed_info that scrape() overwrites), so ranking must not use them;
	// they are kept for picking the file inside the torrent.
	Filename   string
	BingeGroup string
	Languages  []string
	// TorrentURL is a .torrent link given instead of a hash (Jackett); the
	// hash is fetched only if the release gets near the top of a ranking.
	TorrentURL string
	// ScraperType is the kind of scraper that found it (Torrentio, Comet,
	// Zilean, Jackett, Nyaa, Newznab).
	ScraperType string
}

type Client struct {
	BaseURL, Opts, Instance string
	HTTP                    *http.Client
}

func NewTorrentio() *Client {
	return &Client{BaseURL: TorrentioURL, Opts: TorrentioOpts, Instance: "Torrentio",
		HTTP: &http.Client{Timeout: 20 * time.Second}}
}

// Stream is Torrentio's JSON for one stream.
type Stream struct {
	Title         string `json:"title"`
	InfoHash      string `json:"infoHash"`
	FileIdx       *int   `json:"fileIdx"`
	BehaviorHints struct {
		Filename   string `json:"filename"`
		BingeGroup string `json:"bingeGroup"`
	} `json:"behaviorHints"`
}

// Movie fetches Torrentio streams for an IMDb id.
func (c *Client) Movie(ctx context.Context, imdbID string) ([]Result, error) {
	return c.streams(ctx, fmt.Sprintf("%s/%s/stream/movie/%s.json", c.BaseURL, c.Opts, url.PathEscape(imdbID)))
}

// Episode lists releases for one episode: episode files and the packs that
// hold it (FileIdx then points at the episode inside the pack).
func (c *Client) Episode(ctx context.Context, imdbID string, season, episode int) ([]Result, error) {
	return c.streams(ctx, fmt.Sprintf("%s/%s/stream/series/%s:%d:%d.json", c.BaseURL, c.Opts, url.PathEscape(imdbID), season, episode))
}

// Kitsu lists releases of an anime episode by Kitsu id and absolute
// number, where Torrentio has far more anime than under IMDb ids.
func (c *Client) Kitsu(ctx context.Context, kitsuID, episode int) ([]Result, error) {
	return c.streams(ctx, fmt.Sprintf("%s/%s/stream/series/kitsu:%d:%d.json", c.BaseURL, c.Opts, kitsuID, episode))
}

func (c *Client) streams(ctx context.Context, u string) ([]Result, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, redact.Err(err)
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		// The address holds the owner's options, debrid key included.
		return nil, fmt.Errorf("torrentio: %w", redact.Err(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("torrentio: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Streams []Stream `json:"streams"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("torrentio: %w", err)
	}
	return ParseStreams(body.Streams, c.Instance), nil
}

var (
	sizeEmojiRe   = regexp2.MustCompile(`💾\s*([\d.]+)\s*(\w+)`, regexp2.None)
	sizeLenientRe = regexp2.MustCompile(`([\d.]+)\s*(\w+)`, regexp2.None)
	seederRe      = regexp2.MustCompile(`👤\s*(\d+)`, regexp2.None)
	sourceRe      = regexp2.MustCompile(`⚙️\s*(\S+)`, regexp2.None)
	fnameSizeRe   = regexp2.MustCompile(`(?i)\[([\d.]+)\s*([GTKM]B)\]`, regexp2.None)
	// cli_debrid's flag pattern is a character class of regional indicator
	// letters, so it collects letters, not whole flags.
	flagLetters = "🇬🇧🇷🇺🇺🇦🇫🇷🇩🇪🇪🇸🇲🇽"
)

// parseSize is torrentio.parse_size: the 💾 size, else the first
// number+word, with unrecognised units returned as they are.
func parseSize(line string) float64 {
	m, _ := sizeEmojiRe.FindStringMatch(line)
	if m == nil {
		m, _ = sizeLenientRe.FindStringMatch(line)
	}
	if m == nil {
		return 0
	}
	num := strings.TrimSpace(m.GroupByNumber(1).String())
	if num == "" || num == "." {
		return 0
	}
	size, err := strconv.ParseFloat(num, 64)
	if err != nil {
		return 0
	}
	unit := strings.ToLower(m.GroupByNumber(2).String())
	switch {
	case strings.HasPrefix(unit, "g") || strings.HasPrefix(unit, "г"):
		return size
	case strings.HasPrefix(unit, "m") || strings.HasPrefix(unit, "м"):
		return size / 1024
	case strings.HasPrefix(unit, "t") || strings.HasPrefix(unit, "т"):
		return size * 1024
	case strings.HasPrefix(unit, "k") || strings.HasPrefix(unit, "к"):
		return size / (1024 * 1024)
	}
	return size
}

func parseSeeder(line string) int {
	if m, _ := seederRe.FindStringMatch(line); m != nil {
		n, _ := strconv.Atoi(m.GroupByNumber(1).String())
		return n
	}
	return 0
}

func round2(x float64) float64 {
	r, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', 2, 64), 64)
	return r
}

// ParseStreams is torrentio.parse_results.
func ParseStreams(streams []Stream, instance string) []Result {
	var out []Result
	for _, s := range streams {
		if s.Title == "" || s.InfoHash == "" {
			continue
		}
		lines := strings.Split(s.Title, "\n")
		name := strings.TrimSpace(lines[0])
		size, seeders, site := 0.0, 0, ""
		sizeFound := false
		langs := map[string]bool{}
		for _, line := range lines[1:] {
			line = strings.TrimSpace(line)
			if v := parseSize(line); v > 0 {
				size, sizeFound = v, true
			}
			if v := parseSeeder(line); v > 0 {
				seeders = v
			}
			if m, _ := sourceRe.FindStringMatch(line); m != nil {
				site = m.GroupByNumber(1).String()
			}
			for _, r := range line {
				if strings.ContainsRune(flagLetters, r) {
					langs[string(r)] = true
				}
			}
		}
		if !sizeFound && s.BehaviorHints.Filename != "" {
			if m, _ := fnameSizeRe.FindStringMatch(s.BehaviorHints.Filename); m != nil {
				if v, err := strconv.ParseFloat(m.GroupByNumber(1).String(), 64); err == nil {
					switch strings.ToUpper(m.GroupByNumber(2).String()) {
					case "GB":
						size = v
					case "MB":
						size = v / 1024
					case "TB":
						size = v * 1024
					case "KB":
						size = v / (1024 * 1024)
					}
				}
			}
		}
		magnet := "magnet:?xt=urn:btih:" + s.InfoHash
		if s.FileIdx != nil {
			dn := s.BehaviorHints.Filename
			if dn == "" {
				dn = name
			}
			if dn != "" {
				magnet += "&dn=" + url.QueryEscape(dn) + "&so=" + strconv.Itoa(*s.FileIdx)
			} else {
				magnet += "&so=" + strconv.Itoa(*s.FileIdx)
			}
		}
		source := instance
		if site != "" {
			source += " - " + site
		}
		r := Result{Title: name, SizeGB: round2(size), Source: source, Indexer: site, Magnet: magnet,
			Seeders: seeders, InfoHash: s.InfoHash, FileIdx: s.FileIdx,
			Filename: s.BehaviorHints.Filename, BingeGroup: s.BehaviorHints.BingeGroup}
		for l := range langs {
			r.Languages = append(r.Languages, l)
		}
		out = append(out, r)
	}
	return out
}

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
