package scrape

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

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
