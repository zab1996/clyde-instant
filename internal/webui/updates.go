package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Update checks: GitHub's newest release of Clyde Instant, asked every six
// hours, is shown in the top bar when it is newer than this one.
// CLYDE_INSTANT_UPDATE_CHECK=0 turns it off.

const (
	releasesURL = "https://api.github.com/repos/zab1996/clyde-instant/releases?per_page=5"
	updateEvery = 6 * time.Hour
)

// Release is a published version.
type Release struct {
	Tag, URL string
}

type updates struct {
	mu      sync.Mutex
	latest  Release
	checked time.Time
	running bool
}

// newer returns the release to point at, if there is a newer one; it asks
// GitHub in the background when the last answer is old.
func (s *Server) newer() (Release, bool) {
	if !s.CheckUpdates || os.Getenv("CLYDE_INSTANT_UPDATE_CHECK") == "0" || !strings.Contains(AppVersion, ".") {
		return Release{}, false
	}
	u := &s.updates
	u.mu.Lock()
	latest, due := u.latest, time.Since(u.checked) > updateEvery && !u.running
	if due {
		u.running = true
	}
	u.mu.Unlock()
	if due {
		go s.checkUpdates()
	}
	if latest.Tag == "" || !versionLess(AppVersion, latest.Tag) {
		return Release{}, false
	}
	return latest, true
}

func (s *Server) checkUpdates() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rel, err := latestRelease(ctx, s.httpClient(), releasesURL)
	u := &s.updates
	u.mu.Lock()
	defer u.mu.Unlock()
	u.running, u.checked = false, time.Now()
	if err != nil {
		slog.Debug("update check", "err", err)
		return
	}
	u.latest = rel
}

func (s *Server) httpClient() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return http.DefaultClient
}

// latestRelease is the newest published release, pre-releases included
// (every release is one while Clyde Instant is in alpha); drafts are skipped.
func latestRelease(ctx context.Context, c *http.Client, url string) (Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Release{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.Do(req)
	if err != nil {
		return Release{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Release{}, fmt.Errorf("GitHub releases: HTTP %d", resp.StatusCode)
	}
	var list []struct {
		Tag   string `json:"tag_name"`
		URL   string `json:"html_url"`
		Draft bool   `json:"draft"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return Release{}, err
	}
	var best Release
	for _, r := range list {
		if !r.Draft && (best.Tag == "" || versionLess(best.Tag, r.Tag)) {
			best = Release{Tag: r.Tag, URL: r.URL}
		}
	}
	return best, nil
}

// versionLess compares versions like "0.1.0-alpha.9" and "v0.1.0-alpha.10"
// (semantic versioning; a local "-dev" build counts as the version it is
// built from).
func versionLess(a, b string) bool {
	pa, pb := parseVersion(a), parseVersion(b)
	for i := range 3 {
		if pa.core[i] != pb.core[i] {
			return pa.core[i] < pb.core[i]
		}
	}
	// A release is newer than its pre-releases.
	switch {
	case len(pa.pre) == 0 || len(pb.pre) == 0:
		return len(pa.pre) > 0 && len(pb.pre) == 0
	}
	for i := 0; i < len(pa.pre) && i < len(pb.pre); i++ {
		x, xerr := strconv.Atoi(pa.pre[i])
		y, yerr := strconv.Atoi(pb.pre[i])
		switch {
		case xerr == nil && yerr == nil && x != y:
			return x < y
		case (xerr == nil) != (yerr == nil):
			return xerr == nil // numbers sort before words
		case xerr != nil && pa.pre[i] != pb.pre[i]:
			return pa.pre[i] < pb.pre[i]
		}
	}
	return len(pa.pre) < len(pb.pre)
}

type version struct {
	core [3]int
	pre  []string
}

func parseVersion(v string) version {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.Index(v, "-dev"); i >= 0 {
		v = v[:i]
	}
	if i := strings.IndexByte(v, '+'); i >= 0 {
		v = v[:i]
	}
	core, pre, _ := strings.Cut(v, "-")
	var out version
	for i, p := range strings.SplitN(core, ".", 3) {
		out.core[i], _ = strconv.Atoi(p)
	}
	if pre != "" {
		out.pre = strings.Split(pre, ".")
	}
	return out
}
