package subtitles

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/zab1996/clyde-instant/internal/lang"
)

// TVsubtitles (tvsubtitles.net): TV only, no account. It has no API: the
// show is found through its search page, the episode on the season page,
// the subtitles on the episode page, and a download page hands out the zip's
// path in a few JavaScript string pieces.
type TVsubtitles struct {
	Base string // default https://www.tvsubtitles.net

	mu    sync.Mutex
	shows map[string]int // "title|year" -> show id
}

func (t *TVsubtitles) Name() string { return "TVsubtitles" }

func (t *TVsubtitles) base() string {
	if t.Base != "" {
		return t.Base
	}
	return "https://www.tvsubtitles.net"
}

// tvsLang maps the site's flag names to ISO 639-1 where they differ.
var tvsLang = map[string]string{"br": "pt", "ua": "uk", "gr": "el", "cn": "zh", "jp": "ja", "cz": "cs"}

var (
	tvsShowRe    = regexp.MustCompile(`<a href="/tvshow-(\d+)\.html">([^<]+)</a>`)
	tvsShowName  = regexp.MustCompile(`^(.+?)(?: \(?\d{4}\)?| \((?:US|UK)\))? \((\d{4})-\d{4}\)$`)
	tvsEpisodeRe = regexp.MustCompile(`<td>(\d+)x(\d+)</td>\s*<td[^>]*>\s*<a href="episode-(\d+)\.html"`)
	tvsSubRe     = regexp.MustCompile(`(?s)<a href="/subtitle-(\d+)\.html">\s*<div[^>]*class="subtitlen"[^>]*>(.*?)</div>\s*</a>`)
	tvsFlagRe    = regexp.MustCompile(`images/flags/([a-z]{2})\.gif`)
	tvsH5Re      = regexp.MustCompile(`(?s)<h5[^>]*>(.*?)</h5>`)
	tvsVotesRe   = regexp.MustCompile(`<span style="color:red">(\d+)</span>/<span style="color:green">(\d+)</span>`)
	tvsTagRe     = regexp.MustCompile(`<[^>]+>`)
	tvsPiecesRe  = regexp.MustCompile(`var\s*s(\d+)\s*=\s*'([^']*)'`)
)

func (t *TVsubtitles) page(ctx context.Context, path string, form url.Values) (string, error) {
	var req *http.Request
	var err error
	if form != nil {
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, t.base()+path, strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	} else {
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, t.base()+path, nil)
	}
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Referer", t.base()+"/")
	body, status, err := do(req)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK {
		return "", httpErr("TVsubtitles", status)
	}
	return string(body), nil
}

func normShow(s string) string {
	return strings.Join(wordRe.FindAllString(strings.ToLower(html.UnescapeString(s)), -1), " ")
}

var wordRe = regexp.MustCompile(`[\p{L}\p{N}]+`)

// showID finds the show by name and, when known, the year it started.
func (t *TVsubtitles) showID(ctx context.Context, title string, year int) (int, error) {
	key := normShow(title) + "|" + strconv.Itoa(year)
	t.mu.Lock()
	if id, ok := t.shows[key]; ok {
		t.mu.Unlock()
		return id, nil
	}
	t.mu.Unlock()
	body, err := t.page(ctx, "/search2.php", url.Values{"qs": {title}})
	if err != nil {
		return 0, err
	}
	id := 0
	for _, m := range tvsShowRe.FindAllStringSubmatch(body, -1) {
		nm := tvsShowName.FindStringSubmatch(strings.TrimSpace(html.UnescapeString(m[2])))
		if nm == nil || normShow(nm[1]) != normShow(title) {
			continue
		}
		if first, _ := strconv.Atoi(nm[2]); year > 0 && first != year && first != year+1 && first != year-1 {
			continue
		}
		id, _ = strconv.Atoi(m[1])
		break
	}
	t.mu.Lock()
	if t.shows == nil {
		t.shows = map[string]int{}
	}
	t.shows[key] = id
	t.mu.Unlock()
	return id, nil
}

func (t *TVsubtitles) Search(ctx context.Context, q Query, l lang.Language) ([]Candidate, error) {
	if !q.IsEpisode() || q.Title == "" {
		return nil, nil
	}
	show, err := t.showID(ctx, q.Title, q.Year)
	if err != nil || show == 0 {
		return nil, err
	}
	season, err := t.page(ctx, fmt.Sprintf("/tvshow-%d-%d.html", show, q.Season), nil)
	if err != nil {
		return nil, err
	}
	episodeID := 0
	for _, m := range tvsEpisodeRe.FindAllStringSubmatch(season, -1) {
		s, _ := strconv.Atoi(m[1])
		e, _ := strconv.Atoi(m[2])
		if s == q.Season && e == q.Episode {
			episodeID, _ = strconv.Atoi(m[3])
			break
		}
	}
	if episodeID == 0 {
		return nil, nil
	}
	ep, err := t.page(ctx, fmt.Sprintf("/episode-%d.html", episodeID), nil)
	if err != nil {
		return nil, err
	}
	var out []Candidate
	for _, m := range tvsSubRe.FindAllStringSubmatch(ep, -1) {
		block := m[2]
		flag := tvsFlagRe.FindStringSubmatch(block)
		if flag == nil {
			continue
		}
		code := flag[1]
		if c, ok := tvsLang[code]; ok {
			code = c
		}
		if !lang.Same(code, l.Code1) {
			continue
		}
		release := ""
		if h := tvsH5Re.FindStringSubmatch(block); h != nil {
			release = strings.TrimSpace(html.UnescapeString(tvsTagRe.ReplaceAllString(h[1], "")))
		}
		// "Show 1x02 (DVDRip.ORPHEUS)": the part in brackets is the release.
		if i, j := strings.LastIndex(release, "("), strings.LastIndex(release, ")"); i >= 0 && j > i {
			release = release[i+1 : j]
		}
		good := 0
		if v := tvsVotesRe.FindStringSubmatch(block); v != nil {
			good, _ = strconv.Atoi(v[2])
		}
		id := m[1]
		out = append(out, Candidate{Provider: t.Name(), ID: id, Lang: l, Release: release, Downloads: good,
			fetch: func(ctx context.Context) ([]byte, error) { return t.download(ctx, id) }})
	}
	return out, nil
}

// download follows the download page's JavaScript pieces to the zip.
func (t *TVsubtitles) download(ctx context.Context, id string) ([]byte, error) {
	page, err := t.page(ctx, "/download-"+id+".html", nil)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(page, "PK") {
		return []byte(page), nil
	}
	pieces := map[int]string{}
	maxN := 0
	for _, m := range tvsPiecesRe.FindAllStringSubmatch(page, -1) {
		n, _ := strconv.Atoi(m[1])
		pieces[n] = m[2]
		maxN = max(maxN, n)
	}
	var path strings.Builder
	for n := 1; n <= maxN; n++ {
		path.WriteString(pieces[n])
	}
	if path.Len() == 0 {
		return nil, fmt.Errorf("TVsubtitles: no download link for subtitle %s", id)
	}
	u := t.base() + "/" + strings.TrimPrefix((&url.URL{Path: path.String()}).EscapedPath(), "/")
	data, status, err := get(ctx, u, map[string]string{"Referer": t.base() + "/subtitle-" + id + ".html"})
	if err == nil && status != http.StatusOK {
		err = httpErr("TVsubtitles download", status)
	}
	return data, err
}
