package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/config"
)

// Sharing a log, as in Clyde: the recent log with a summary of the settings
// is uploaded to a public paste site and the owner gets a link. The summary
// lists only chosen fields, and everything private is replaced in two ways:
// the values known from the settings wherever they appear, then anything
// that looks like a credential, an outside address or a personal link.

const pasteSite = "https://paste.c-net.org/"

const hidden = "[hidden]"

type scrubber struct{ values *strings.Replacer }

func privateHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast())
}

// newScrubber collects the private values of the settings.
func newScrubber(c config.Config, extra []string) scrubber {
	vals := append([]string{c.Subs.APIKey, c.Subs.Username, c.Subs.Password, c.Subs.OrgUsername, c.Subs.OrgPassword, c.Subs.SubDLKey, c.Subs.SubSourceKey}, extra...)
	for _, v := range c.Keys {
		vals = append(vals, v)
	}
	for _, p := range c.Usenet {
		vals = append(vals, p.Username, p.Password)
	}
	for _, x := range c.Indexers {
		vals = append(vals, x.APIKey)
	}
	for _, x := range c.Scrapers {
		vals = append(vals, x.APIKey)
		if u, err := url.Parse(x.URL); err == nil { // add-on addresses hold their settings
			for _, part := range strings.Split(u.Path, "/") {
				if len(part) >= 16 {
					vals = append(vals, part)
				}
			}
		}
	}
	for _, p := range c.Server.Publish {
		if u, err := url.Parse(p); err == nil && u.Hostname() != "" && !privateHost(u.Hostname()) {
			vals = append(vals, u.Hostname())
		}
	}
	seen := map[string]bool{}
	var all []string
	for _, v := range vals {
		if v = strings.TrimSpace(v); len(v) < 4 {
			continue
		}
		js, _ := json.Marshal(v)
		for _, form := range []string{v, url.QueryEscape(v), url.PathEscape(v), strings.Trim(string(js), `"`)} {
			if !seen[form] {
				seen[form] = true
				all = append(all, form)
			}
		}
	}
	// Longest first, so a value inside another does not leave its rest.
	sort.Slice(all, func(i, j int) bool { return len(all[i]) > len(all[j]) })
	var pairs []string
	for _, v := range all {
		pairs = append(pairs, v, hidden)
	}
	return scrubber{strings.NewReplacer(pairs...)}
}

var (
	shareSecret = regexp.MustCompile(`(?i)((?:x-plex-token|token|session|api[_-]?key|password|passwd|secret|authorization|passkey|owner_id|machine_id|x-plex-[a-z-]*(?:identifier|session-id|playback-id|device-name|username))(?:=|%3d|\\?":\s*\\?"|:\s+))[^&\s"\\,;]+`)
	shareLink   = regexp.MustCompile(`(?i)(https?)://([^/\s"'\\\])>]+)([^\s"'\\\])>]*)`)
	shareEsc    = regexp.MustCompile(`(?i)https?%3a%2f%2f[^&\s"]+`)
	shareEmail  = regexp.MustCompile(`[\w.+-]+(?:@|%40)[\w-]+\.[\w.-]+`)
	shareIPv4   = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)
	shareIPv6   = regexp.MustCompile(`(?i)\b[0-9a-f]{1,4}(?::[0-9a-f]{0,4}){3,7}`)
)

func (s scrubber) line(l string) string {
	l = s.values.Replace(l)
	// Outside links keep their site: debrid and NZB links work for anyone.
	l = shareLink.ReplaceAllStringFunc(l, func(m string) string {
		p := shareLink.FindStringSubmatch(m)
		host := p[2]
		if i := strings.LastIndex(host, "@"); i >= 0 {
			host = host[i+1:]
		}
		if len(p[3]) > 1 {
			return p[1] + "://" + host + "/…"
		}
		return p[1] + "://" + host + p[3]
	})
	l = shareEsc.ReplaceAllString(l, hidden)
	l = shareSecret.ReplaceAllString(l, "${1}"+hidden)
	l = shareEmail.ReplaceAllString(l, hidden)
	hideIP := func(m string) string {
		if net.ParseIP(m) == nil || privateHost(m) {
			return m
		}
		return hidden
	}
	return shareIPv6.ReplaceAllStringFunc(shareIPv4.ReplaceAllStringFunc(l, hideIP), hideIP)
}

func onOff(b bool) string { return map[bool]string{true: "on", false: "off"}[b] }

// settingsSummary is what helps explain a log; no addresses, logins or keys.
func (s *Server) settingsSummary(ctx context.Context) string {
	c := s.Config.Get()
	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	p("Clyde Instant %s on %s/%s", AppVersion, runtime.GOOS, runtime.GOARCH)
	p("Direct play only: %s · convert sound for browsers: %s · Usenet mode: %s · Usenet disk cache: %d GB", onOff(c.Playback.DirectPlayOnly), onOff(c.Playback.ConvertBrowserAudio),
		map[bool]string{true: "priority", false: "balanced"}[c.UsenetMode == "priority"], c.Storage.CacheMaxGB)
	if u, err := url.Parse(c.PosterURL); err == nil && u.Host != "" {
		p("Posters from: %s", u.Hostname())
	}
	var set []string
	for k, ok := range s.App.Keys() {
		if ok {
			set = append(set, k)
		}
	}
	sort.Strings(set)
	p("Keys set: %s", strings.Join(set, ", "))
	for _, u := range c.Usenet {
		p("Usenet provider: %s · %s · %d connections · priority %d · backfill %s · TLS %s", u.Host, onOff(u.Enabled), u.Connections, u.Priority, onOff(u.Backfill), onOff(u.TLS))
	}
	for _, x := range c.Indexers {
		p("Indexer: %s · %s · daily limit %d", x.Name, onOff(x.Enabled), x.DailyLimit)
	}
	for _, x := range c.ScraperList() {
		p("Scraper: %s · %s · %s", x.Name, x.Type, onOff(x.Enabled))
	}
	sub := c.Subs
	p("Subtitles: %s · languages %s · OpenSubtitles %s · SubDL %s · SubSource %s · Gestdown %s · TVsubtitles %s", onOff(sub.Auto), strings.Join(sub.Languages, ","),
		onOff(sub.OpenSubtitles), onOff(sub.SubDLKey != ""), onOff(sub.SubSourceKey != ""), onOff(sub.Gestdown), onOff(sub.TVsubtitles))
	versions, active := s.App.Versions()
	if v, ok := versions[active]; ok {
		js, _ := json.Marshal(v)
		p("Active Version %q: %s", active, js)
	}
	for _, l := range systemSummary(ctx, c) {
		p("%s", l)
	}
	if s.Diagnostics != nil {
		for _, l := range s.Diagnostics(ctx) {
			p("%s", l)
		}
	}
	for _, x := range s.App.Status(ctx).Budget {
		state := "ok"
		if x.PausedTill.After(time.Now()) {
			state = "paused until " + x.PausedTill.Format("15:04") + ", " + x.PausedWhy
		}
		p("Requests today: %s %d (limit %d) · %s", x.Name, x.Today, x.Daily, state)
	}
	return b.String()
}

// shareText is exactly what is uploaded (and downloaded).
func (s *Server) shareText(ctx context.Context) string {
	extra := []string{s.MachineID, s.App.Status(ctx).Owner}
	for _, v := range s.rowViewers(ctx) {
		extra = append(extra, v.Name)
	}
	if s.Private != nil {
		extra = append(extra, s.Private()...)
	}
	scrub := newScrubber(s.Config.Get(), extra)
	var b strings.Builder
	b.WriteString("=== Clyde Instant: settings (keys, logins and outside addresses hidden) ===\n")
	for _, l := range strings.Split(s.settingsSummary(ctx), "\n") {
		b.WriteString(scrub.line(l) + "\n")
	}
	b.WriteString("=== Log ===\n")
	if s.Logs != nil {
		lines, _ := s.Logs.Query(0, "debug", "", 0)
		for _, l := range lines {
			fmt.Fprintf(&b, "%s %-5s %s\n", l.Time.Format(time.RFC3339), l.Level, scrub.line(l.Msg+" "+l.Text))
		}
	}
	return b.String()
}

func (s *Server) logsDownload(w http.ResponseWriter, r *http.Request, attach bool) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if attach {
		w.Header().Set("Content-Disposition", `attachment; filename="clyde-instant.log"`)
	}
	io.WriteString(w, s.shareText(r.Context()))
}

// logsShare uploads the log and answers with its public link.
func (s *Server) logsShare(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	link, err := s.uploadLog(r.Context(), s.shareText(r.Context()))
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"url": link})
}

func (s *Server) uploadLog(ctx context.Context, text string) (string, error) {
	site := s.PasteSite
	if site == "" {
		site = pasteSite
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, site, strings.NewReader(text))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	req.Header.Set("X-FileName", "clyde-instant.log")
	req.Header.Set("User-Agent", "Clyde Instant")
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return "", errors.New("the paste site could not be reached; use Download instead")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	link := strings.TrimSpace(string(body))
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(link, site) || strings.ContainsAny(link, " \n<>\"") {
		return "", fmt.Errorf("the paste site refused the log (HTTP %d); use Download instead", resp.StatusCode)
	}
	return link, nil
}
