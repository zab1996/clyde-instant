// Package budget keeps Clyde Instant polite to the services it calls.
//
// Every outbound HTTP request goes through one Transport. Requests to a known
// service (TMDB, Torrentio, an indexer, a debrid API...) are rate limited per
// service, counted per day, optionally capped per day, and paused when the
// service says it is overloaded (429/503, Retry-After) or out of quota (a
// Newznab "request limit reached"). A paused or capped service fails at once
// with ErrLimited instead of being retried, so a big library or an impatient
// viewer can never turn into a burst of API calls. Hosts that are not a known
// service (debrid download CDNs, Usenet) pass through untouched.
package budget

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/fsutil"
)

// ErrLimited is returned instead of calling a service that is paused, over
// its daily cap, or would need too long a wait.
var ErrLimited = errors.New("request budget")

// LimitedError says which service refused and until when.
type LimitedError struct {
	Service string
	Reason  string
	Until   time.Time
}

func (e *LimitedError) Error() string {
	if e.Until.IsZero() {
		return fmt.Sprintf("%s: %s", e.Service, e.Reason)
	}
	return fmt.Sprintf("%s: %s until %s", e.Service, e.Reason, e.Until.Local().Format("15:04"))
}

func (e *LimitedError) Unwrap() error { return ErrLimited }

// Rule is a service's allowance.
type Rule struct {
	PerSecond float64 // steady rate
	Burst     int     // requests allowed back to back
	Daily     int     // 0: no daily cap
	// BusyPerItem: a 503 is about the one item asked for (Real-Debrid's
	// hoster_unavailable), not the service, so it does not pause it.
	BusyPerItem bool
	// DownloadsFirst: an NZB download, which a viewer waits for, goes before
	// searches in the queue. For services with a slow rate.
	DownloadsFirst bool
}

// maxWait is the longest a request queues for a rate slot. Longer means the
// service is being asked far too often; failing is better than stalling Play.
const maxWait = 10 * time.Second

// Service is one rate-limited, counted service.
type Service struct {
	Name string

	mu       sync.Mutex
	rule     Rule
	tokens   float64
	last     time.Time
	pause    time.Time
	pauseWhy string
	backoff  time.Duration
	day      string
	count    int
	refused  int
	first    int            // requests queued that go before the others
	learned  int            // daily limit the service reported itself (Newznab apilimits)
	kinds    map[string]int // today's requests by kind (see kindOf)
	reg      *Registry
}

// Stat is a service's state for the status page.
type Stat struct {
	Name       string    `json:"name"`
	Today      int       `json:"today"`
	Daily      int       `json:"daily"`
	Refused    int       `json:"refused"`
	PerSecond  float64   `json:"per_second"`
	PausedTill time.Time `json:"paused_till,omitzero"`
	PausedWhy  string    `json:"paused_why,omitempty"`
	// Kinds are today's most asked kinds of request, busiest first.
	Kinds []Kind `json:"kinds,omitempty"`
}

// Kind is a kind of request and how often it was made today.
type Kind struct {
	What  string `json:"what"`
	Count int    `json:"count"`
}

var (
	idsRe   = regexp.MustCompile(`/[0-9]+`)
	tokenRe = regexp.MustCompile(`/[A-Za-z0-9_-]{20,}`) // keys inside paths
)

// kindOf names a request without its ids or keys: "GET /3/movie/N",
// "GET /api ?t=tvsearch".
func kindOf(r *http.Request) string {
	p := tokenRe.ReplaceAllString(idsRe.ReplaceAllString(r.URL.Path, "/N"), "/…")
	if t := r.URL.Query().Get("t"); t != "" {
		p += " ?t=" + t
	}
	return r.Method + " " + p
}

// count adds a request of kind to today's.
func (s *Service) countKind(kind string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rollLocked(time.Now())
	if s.kinds == nil {
		s.kinds = map[string]int{}
	}
	if len(s.kinds) < 200 { // ids that look like names should not grow it forever
		s.kinds[kind]++
	} else if _, ok := s.kinds[kind]; ok {
		s.kinds[kind]++
	}
}

func today(t time.Time) string { return t.UTC().Format("2006-01-02") }

// nextMidnight is when daily quotas reset (indexers count in UTC days).
func nextMidnight(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day()+1, 0, 0, 0, 0, time.UTC)
}

func (s *Service) rollLocked(now time.Time) {
	if d := today(now); d != s.day {
		s.day, s.count, s.refused, s.kinds = d, 0, 0, nil
	}
}

// Take reserves one request, waiting for a rate slot when needed.
func (s *Service) Take(ctx context.Context) error { return s.take(ctx, false) }

// take is Take; first puts the request before those that are not.
func (s *Service) take(ctx context.Context, first bool) error {
	if first {
		s.mu.Lock()
		s.first++
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			s.first--
			s.mu.Unlock()
		}()
	}
	for {
		s.mu.Lock()
		now := time.Now()
		s.rollLocked(now)
		if now.Before(s.pause) {
			err := &LimitedError{Service: s.Name, Reason: s.pauseWhy, Until: s.pause}
			s.refused++
			s.mu.Unlock()
			return err
		}
		if daily := s.dailyLocked(); daily > 0 && s.count >= daily {
			err := &LimitedError{Service: s.Name, Reason: fmt.Sprintf("daily cap of %d reached", daily), Until: nextMidnight(now)}
			s.refused++
			s.mu.Unlock()
			return err
		}
		if s.rule.PerSecond <= 0 {
			s.count++
			s.mu.Unlock()
			s.reg.dirty()
			return nil
		}
		burst := float64(max(s.rule.Burst, 1))
		if !s.last.IsZero() {
			s.tokens = math.Min(burst, s.tokens+now.Sub(s.last).Seconds()*s.rule.PerSecond)
		} else {
			s.tokens = burst
		}
		s.last = now
		yield := !first && s.first > 0
		if s.tokens >= 1 && !yield {
			s.tokens--
			s.count++
			s.mu.Unlock()
			s.reg.dirty()
			return nil
		}
		wait := time.Duration((1 - s.tokens) / s.rule.PerSecond * float64(time.Second))
		if yield {
			wait = max(wait, 50*time.Millisecond) // the slot is there, but not for this one
		}
		if wait > maxWait {
			s.refused++
			s.mu.Unlock()
			return &LimitedError{Service: s.Name, Reason: "too many requests queued"}
		}
		s.mu.Unlock()
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// downloadFirst reports whether r is an NZB download that skips the queue.
func (s *Service) downloadFirst(r *http.Request) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rule.DownloadsFirst && r.URL.Query().Get("t") == "get"
}

// dailyLocked is the cap in force: the one set in Settings, else the one
// the service reported.
func (s *Service) dailyLocked() int {
	if s.rule.Daily > 0 {
		return s.rule.Daily
	}
	return s.learned
}

// Report takes the usage a service states about itself (a Newznab
// indexer's apilimits: hits used and allowed in its window). Our count is
// raised to match, its limit is used when none is set, and when the limit
// is reached the service is paused until resetAt (or the next UTC
// midnight when it does not say). limit 0: it only says what was used, so a
// limit set in Settings counts everything that uses the account.
func (s *Service) Report(used, limit int, resetAt time.Time) {
	now := time.Now()
	s.mu.Lock()
	s.rollLocked(now)
	if limit > 0 {
		s.learned = limit
	}
	if used > s.count {
		s.count = used
	}
	s.mu.Unlock()
	s.reg.dirty()
	if limit > 0 && used >= limit {
		if !resetAt.After(now) {
			resetAt = nextMidnight(now)
		}
		s.Pause(resetAt, fmt.Sprintf("indexer reports %d of %d API hits used", used, limit))
	}
}

// Pause stops calls to the service until the given time.
func (s *Service) Pause(until time.Time, why string) {
	s.mu.Lock()
	if until.After(s.pause) {
		s.pause, s.pauseWhy = until, why
	}
	s.mu.Unlock()
	s.reg.dirty()
}

// PauseUntilReset pauses a service until its daily quota resets.
func (s *Service) PauseUntilReset(why string) { s.Pause(nextMidnight(time.Now()), why) }

// Resume lifts a pause whose cause is gone (the owner fixed the API key).
func (s *Service) Resume() {
	s.mu.Lock()
	s.pause, s.pauseWhy, s.backoff = time.Time{}, "", 0
	s.mu.Unlock()
	if s.reg != nil {
		s.reg.mu.Lock()
		delete(s.reg.restored.Pause, s.Name)
		s.reg.mu.Unlock()
	}
	s.reg.dirty()
}

// Overloaded pauses after a 429/503: Retry-After when the service gives
// one, else a backoff that doubles from one minute up to an hour.
func (s *Service) Overloaded(retryAfter string, status int) {
	s.mu.Lock()
	d := parseRetryAfter(retryAfter)
	if d <= 0 && status == http.StatusServiceUnavailable && s.rule.BusyPerItem {
		s.mu.Unlock()
		return
	}
	if d <= 0 {
		if s.backoff == 0 {
			s.backoff = time.Minute
		} else {
			s.backoff = min(2*s.backoff, time.Hour)
		}
		d = s.backoff
	}
	s.mu.Unlock()
	s.Pause(time.Now().Add(d), "HTTP "+strconv.Itoa(status))
}

// OK resets the backoff after a normal answer.
func (s *Service) OK() {
	s.mu.Lock()
	s.backoff = 0
	s.mu.Unlock()
}

// SetRule changes the allowance (e.g. an indexer's daily cap from Settings).
func (s *Service) SetRule(r Rule) {
	s.mu.Lock()
	s.rule = r
	s.mu.Unlock()
}

func parseRetryAfter(v string) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil {
		return min(time.Duration(n)*time.Second, 6*time.Hour)
	}
	if t, err := http.ParseTime(v); err == nil {
		return min(time.Until(t), 6*time.Hour)
	}
	return 0
}

func (s *Service) stat() Stat {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.rollLocked(now)
	st := Stat{Name: s.Name, Today: s.count, Daily: s.dailyLocked(), Refused: s.refused, PerSecond: s.rule.PerSecond}
	if now.Before(s.pause) {
		st.PausedTill, st.PausedWhy = s.pause, s.pauseWhy
	}
	for k, n := range s.kinds {
		st.Kinds = append(st.Kinds, Kind{k, n})
	}
	sort.Slice(st.Kinds, func(i, j int) bool {
		if st.Kinds[i].Count != st.Kinds[j].Count {
			return st.Kinds[i].Count > st.Kinds[j].Count
		}
		return st.Kinds[i].What < st.Kinds[j].What
	})
	st.Kinds = st.Kinds[:min(len(st.Kinds), 6)]
	return st
}

// Registry maps hosts to services and remembers today's counts on disk, so
// a restart does not reset a daily cap.
type Registry struct {
	mu       sync.Mutex
	services map[string]*Service // by name
	hosts    map[string]*Service // by lower-case host
	path     string
	changed  bool
	// restored is what Load read for services not registered yet: indexers
	// and scrapers come from the settings, later than the file.
	restored saved
}

func NewRegistry() *Registry {
	return &Registry{services: map[string]*Service{}, hosts: map[string]*Service{}}
}

// Default is the process-wide registry, with the built-in services.
var Default = func() *Registry {
	r := NewRegistry()
	for _, d := range builtin {
		r.Register(d.name, d.rule, d.hosts...)
	}
	return r
}()

var builtin = []struct {
	name  string
	rule  Rule
	hosts []string
}{
	// TMDB allows about 50 requests a second.
	{"TMDB", Rule{PerSecond: 40, Burst: 40}, []string{"api.themoviedb.org"}},
	{"TMDB images", Rule{PerSecond: 20, Burst: 40}, []string{"image.tmdb.org"}},
	{"btttr.cc posters", Rule{PerSecond: 20, Burst: 40}, []string{"btttr.cc"}},
	{"TVDB", Rule{PerSecond: 5, Burst: 10}, []string{"api4.thetvdb.com"}},
	{"Torrentio", Rule{PerSecond: 1, Burst: 3}, []string{"torrentio.strem.fun"}},
	{"Nyaa", Rule{PerSecond: 0.5, Burst: 2}, []string{"nyaa.si"}},
	{"Kitsu", Rule{PerSecond: 2, Burst: 4}, []string{"kitsu.io"}},
	// MDBList rows: one request per list an hour.
	{"MDBList", Rule{PerSecond: 1, Burst: 3}, []string{"mdblist.com"}},
	// Trying one release takes up to five requests, with a viewer waiting: the
	// bursts let a whole start through at once. In the busiest minute that is
	// 210 of the 250 Real-Debrid allows and 140 of TorBox's 300.
	{"Real-Debrid", Rule{PerSecond: 3, Burst: 30, BusyPerItem: true}, []string{"api.real-debrid.com"}},
	{"TorBox", Rule{PerSecond: 2, Burst: 20}, []string{"api.torbox.app"}},
	{"TheIntroDB", Rule{PerSecond: 2, Burst: 4}, []string{"api.theintrodb.org"}},
	{"OpenSubtitles", Rule{PerSecond: 1, Burst: 2}, []string{"api.opensubtitles.com"}},
	// opensubtitles.org: 40 requests in 10 seconds.
	{"OpenSubtitles.org", Rule{PerSecond: 2, Burst: 6}, []string{"api.opensubtitles.org"}},
	// SubDL: 2,000 requests a day on a free key; SubSource: 60 a minute.
	{"SubDL", Rule{PerSecond: 1, Burst: 3, Daily: 1900}, []string{"api.subdl.com", "dl.subdl.com"}},
	{"SubSource", Rule{PerSecond: 0.8, Burst: 3}, []string{"api.subsource.net"}},
	{"Gestdown", Rule{PerSecond: 1, Burst: 3}, []string{"api.gestdown.info"}},
	{"TVsubtitles", Rule{PerSecond: 1, Burst: 3}, []string{"www.tvsubtitles.net", "tvsubtitles.net"}},
	{"Plex", Rule{PerSecond: 5, Burst: 10}, []string{"plex.tv", "api.plex.tv", "app.plex.tv", "servers.plex.tv", "discover.provider.plex.tv"}},
}

// Register adds or updates a service and the hosts it answers on.
func (r *Registry) Register(name string, rule Rule, hosts ...string) *Service {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.services[name]
	if s == nil {
		s = &Service{Name: name, reg: r}
		r.services[name] = s
		s.restore(r.restored)
	}
	s.SetRule(rule)
	for _, h := range hosts {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			r.hosts[h] = s
		}
	}
	return s
}

// Service returns a registered service by name, or nil.
func (r *Registry) Service(name string) *Service {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.services[name]
}

// ForHost returns the service answering on host, or nil.
func (r *Registry) ForHost(host string) *Service {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hosts[strings.ToLower(host)]
}

// Stats lists every service that was used today or is paused, busiest first.
func (r *Registry) Stats() []Stat {
	r.mu.Lock()
	svcs := make([]*Service, 0, len(r.services))
	for _, s := range r.services {
		svcs = append(svcs, s)
	}
	r.mu.Unlock()
	var out []Stat
	for _, s := range svcs {
		if st := s.stat(); st.Today > 0 || st.Refused > 0 || !st.PausedTill.IsZero() {
			out = append(out, st)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Today != out[j].Today {
			return out[i].Today > out[j].Today
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (r *Registry) dirty() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.changed = true
	r.mu.Unlock()
}

type saved struct {
	Day     string                `json:"day"`
	Count   map[string]int        `json:"count"`
	Learned map[string]int        `json:"learned,omitempty"` // daily limits services reported
	Pause   map[string]savedPause `json:"pause,omitempty"`
}

type savedPause struct {
	Until time.Time `json:"until"`
	Why   string    `json:"why"`
}

// restore takes over the count, reported limit and pause saved for s.
func (s *Service) restore(sv saved) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if n, ok := sv.Count[s.Name]; ok && sv.Day == today(now) {
		s.day, s.count = sv.Day, n
	}
	if n := sv.Learned[s.Name]; n > 0 {
		s.learned = n
	}
	if p, ok := sv.Pause[s.Name]; ok && p.Until.After(now) && p.Until.After(s.pause) {
		s.pause, s.pauseWhy = p.Until, p.Why
	}
}

// Load restores today's counts and pauses from path and keeps saving there.
// Services registered later get theirs then.
func (r *Registry) Load(path string) error {
	r.mu.Lock()
	r.path = path
	r.mu.Unlock()
	var sv saved
	if err := fsutil.ReadJSON(path, &sv); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.restored = sv
	for _, s := range r.services {
		s.restore(sv)
	}
	return nil
}

// Save writes counts and pauses when anything changed.
func (r *Registry) Save() error {
	r.mu.Lock()
	path, changed, restored := r.path, r.changed, r.restored
	restored.Pause = maps.Clone(restored.Pause)
	r.changed = false
	svcs := make([]*Service, 0, len(r.services))
	for _, s := range r.services {
		svcs = append(svcs, s)
	}
	r.mu.Unlock()
	if path == "" || !changed {
		return nil
	}
	now := time.Now()
	sv := saved{Day: today(now), Count: map[string]int{}, Learned: map[string]int{}, Pause: map[string]savedPause{}}
	// A scraper is only registered when first used: keep what it had.
	if restored.Day == sv.Day {
		maps.Copy(sv.Count, restored.Count)
	}
	maps.Copy(sv.Learned, restored.Learned)
	for name, p := range restored.Pause {
		if p.Until.After(now) {
			sv.Pause[name] = p
		}
	}
	for _, s := range svcs {
		s.mu.Lock()
		s.rollLocked(now)
		if s.count > 0 {
			sv.Count[s.Name] = s.count
		}
		if s.learned > 0 {
			sv.Learned[s.Name] = s.learned
		}
		if now.Before(s.pause) {
			sv.Pause[s.Name] = savedPause{s.pause, s.pauseWhy}
		}
		s.mu.Unlock()
	}
	if err := fsutil.WriteJSON(path, sv); err != nil {
		r.dirty() // try again next time
		return err
	}
	return nil
}

// SaveEvery saves on an interval until ctx ends; the caller saves once more
// when it has stopped serving.
func (r *Registry) SaveEvery(ctx context.Context, d time.Duration) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := r.Save(); err != nil {
				slog.Warn("request counts not saved", "err", err)
			}
		}
	}
}

// Transport applies the registry to every request through Base.
type Transport struct {
	Base http.RoundTripper
	Reg  *Registry
}

// Wrap returns a Transport over base using r.
func (r *Registry) Wrap(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &Transport{Base: base, Reg: r}
}

func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	// host:port first: local services (Zilean, Comet, Jackett) often share
	// one address on different ports.
	s := t.Reg.ForHost(req.URL.Host)
	if s == nil {
		s = t.Reg.ForHost(req.URL.Hostname())
	}
	if s == nil {
		return t.Base.RoundTrip(req)
	}
	if err := s.take(req.Context(), s.downloadFirst(req)); err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	s.countKind(kindOf(req))
	resp, err := t.Base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable:
		s.Overloaded(resp.Header.Get("Retry-After"), resp.StatusCode)
	case resp.StatusCode < 500:
		s.OK()
	}
	return resp, nil
}
