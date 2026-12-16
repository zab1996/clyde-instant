package webui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Update checks: GitHub's releases of Clyde Instant, asked every six hours.
// The newest one is shown in the top bar when this is an older version, and
// all of them on the Release notes page. CLYDE_INSTANT_UPDATE_CHECK=0 turns
// both off.

const (
	releasesURL     = "https://api.github.com/repos/zab1996/clyde-instant/releases?per_page=30"
	releasesPageURL = "https://github.com/zab1996/clyde-instant/releases"
	updateEvery     = 6 * time.Hour
)

// Release is a published version.
type Release struct {
	Tag, Name, URL, Body string
	Published            time.Time
	Prerelease           bool
}

type updates struct {
	mu       sync.Mutex
	releases []Release // newest published first
	checked  time.Time
	running  bool
}

func (s *Server) checksOn() bool {
	return s.CheckUpdates && os.Getenv("CLYDE_INSTANT_UPDATE_CHECK") != "0"
}

// newer returns the release to point at, if there is a newer one; it asks
// GitHub in the background when the last answer is old.
func (s *Server) newer() (Release, bool) {
	if !s.checksOn() || !strings.Contains(AppVersion, ".") {
		return Release{}, false
	}
	return newerThan(AppVersion, s.cachedReleases())
}

// newerThan picks the release to offer a build of version cur. Releases are
// compared by when they were published, not by number, so a renumbering
// (as 0.1.0-alpha.38, then 0.0.1, once were) still counts as newer. A version not in the
// list (a local build, or one older than the list) goes by number.
func newerThan(cur string, list []Release) (Release, bool) {
	if len(list) == 0 {
		return Release{}, false
	}
	for i, r := range list {
		if sameVersion(cur, r.Tag) {
			return list[0], i > 0
		}
	}
	return list[0], versionLess(cur, list[0].Tag)
}

// sameVersion reports whether a build version and a release tag name the
// same version ("0.0.1" or "0.0.1-dev2" and "v0.0.1").
func sameVersion(cur, tag string) bool {
	pa, pb := parseVersion(cur), parseVersion(tag)
	return pa.core == pb.core && strings.Join(pa.pre, ".") == strings.Join(pb.pre, ".")
}

// cachedReleases returns what GitHub last answered, asking again in the
// background when that answer is old.
func (s *Server) cachedReleases() []Release {
	u := &s.updates
	u.mu.Lock()
	list, due := u.releases, time.Since(u.checked) > updateEvery && !u.running
	if due {
		u.running = true
	}
	u.mu.Unlock()
	if due {
		go s.checkUpdates()
	}
	return list
}

// releaseNotes returns the releases for the Release notes page, waiting for
// GitHub when nothing has been fetched yet.
func (s *Server) releaseNotes(ctx context.Context) ([]Release, error) {
	if list := s.cachedReleases(); len(list) > 0 {
		return list, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	list, err := fetchReleases(ctx, s.httpClient(), releasesURL)
	if err != nil {
		return nil, err
	}
	u := &s.updates
	u.mu.Lock()
	u.releases, u.checked = list, time.Now()
	u.mu.Unlock()
	return list, nil
}

func (s *Server) checkUpdates() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	list, err := fetchReleases(ctx, s.httpClient(), releasesURL)
	u := &s.updates
	u.mu.Lock()
	defer u.mu.Unlock()
	u.running, u.checked = false, time.Now()
	if err != nil {
		slog.Debug("update check", "err", err)
		return
	}
	u.releases = list
}

func (s *Server) httpClient() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return http.DefaultClient
}

// fetchReleases lists the published releases, pre-releases included (every
// release was one while Clyde Instant was in alpha), newest published
// first; drafts are skipped.
func fetchReleases(ctx context.Context, c *http.Client, url string) ([]Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub releases: HTTP %d", resp.StatusCode)
	}
	var raw []struct {
		Tag        string    `json:"tag_name"`
		Name       string    `json:"name"`
		URL        string    `json:"html_url"`
		Body       string    `json:"body"`
		Draft      bool      `json:"draft"`
		Prerelease bool      `json:"prerelease"`
		Published  time.Time `json:"published_at"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&raw); err != nil {
		return nil, err
	}
	var list []Release
	for _, r := range raw {
		if r.Draft {
			continue
		}
		list = append(list, Release{Tag: r.Tag, Name: r.Name, URL: r.URL, Body: r.Body, Published: r.Published, Prerelease: r.Prerelease})
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Published.After(list[j].Published) })
	return list, nil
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
