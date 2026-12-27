package subtitles

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/fsutil"

	"github.com/zab1996/clyde-instant/internal/lang"
)

// Sidecar is a subtitle file saved for a title.
type Sidecar struct {
	Lang     lang.Language
	Provider string
	Release  string // the subtitle's own release name
	For      string // the release it was downloaded for
	HI       bool
	Path     string
	At       time.Time
}

// Service finds, downloads and keeps subtitles. Searching may happen when a
// title is opened; downloading only when it plays (Fetch).
type Service struct {
	Dir      string // where downloaded subtitles are kept
	Settings func() config.Subtitles

	mu       sync.Mutex
	searches map[string]searchHit
	os       *OpenSubtitles
	osKey    string
	tvs      *TVsubtitles
	org      *OpenSubtitlesOrg
	orgLogin string
	// overrides replace the real providers (tests).
	overrides []Provider
}

type searchHit struct {
	cands []Candidate
	at    time.Time
}

const (
	searchTTL      = 24 * time.Hour
	emptySearchTTL = 2 * time.Hour
	maxSearches    = 1000
	triesPerLang   = 3
)

func (s *Service) providers(c config.Subtitles) []Provider {
	if s.overrides != nil {
		return s.overrides
	}
	var ps []Provider
	if k := c.OpenSubtitlesKey(); k != "" { // a key of the owner's: OpenSubtitles.com too
		key := k + "\x00" + c.Username + "\x00" + c.Password
		s.mu.Lock()
		if s.os == nil || s.osKey != key {
			s.os, s.osKey = &OpenSubtitles{Key: k, Username: c.Username, Password: c.Password}, key
		}
		ps = append(ps, s.os)
		s.mu.Unlock()
	}
	if user, pass := c.OrgLogin(); c.OpenSubtitles && user != "" {
		s.mu.Lock()
		if s.org == nil || s.orgLogin != user+"\x00"+pass {
			s.org, s.orgLogin = &OpenSubtitlesOrg{Username: user, Password: pass}, user+"\x00"+pass
		}
		ps = append(ps, s.org)
		s.mu.Unlock()
	}
	if c.SubDLKey != "" {
		ps = append(ps, &SubDL{Key: c.SubDLKey})
	}
	if c.SubSourceKey != "" {
		ps = append(ps, &SubSource{Key: c.SubSourceKey})
	}
	if c.Gestdown {
		ps = append(ps, &Gestdown{})
	}
	if c.TVsubtitles {
		s.mu.Lock()
		if s.tvs == nil {
			s.tvs = &TVsubtitles{} // kept: it remembers show ids
		}
		ps = append(ps, s.tvs)
		s.mu.Unlock()
	}
	return ps
}

// Enabled reports whether subtitles are downloaded on Play.
func (s *Service) Enabled() bool {
	c := s.Settings()
	return c.Auto && c.AnyProvider() && len(c.Languages) > 0
}

func (s *Service) wanted(c config.Subtitles, embedded []string) []lang.Language {
	var out []lang.Language
	for _, code := range c.Languages {
		l, ok := lang.Find(code)
		if !ok {
			continue
		}
		has := false
		for _, e := range embedded {
			has = has || lang.Same(e, l.Code1)
		}
		if has && !c.AddWhenEmbedded {
			continue
		}
		out = append(out, l)
	}
	return out
}

// Search looks every wanted language up on every provider and keeps the
// ranked answers (no downloads). Repeats within a day reuse the answer.
func (s *Service) Search(ctx context.Context, q Query, embedded []string) {
	if !s.Enabled() || q.IMDbID == "" && q.TVDBID == 0 {
		return
	}
	c := s.Settings()
	for _, l := range s.wanted(c, embedded) {
		s.searchOrders(ctx, c, q, l)
	}
}

// searchOrders searches with each numbering of the episode in turn until
// one finds subtitles; it returns the numbering that did.
func (s *Service) searchOrders(ctx context.Context, c config.Subtitles, q Query, l lang.Language) (Query, []Candidate) {
	orders := q.orders()
	for _, o := range orders {
		if cands := s.search(ctx, c, o, l); len(cands) > 0 {
			return o, cands
		}
	}
	return orders[0], nil
}

func (s *Service) search(ctx context.Context, c config.Subtitles, q Query, l lang.Language) []Candidate {
	key := titleKey(q) + "|" + l.Code1 + "|" + q.Release
	s.mu.Lock()
	if h, ok := s.searches[key]; ok {
		ttl := searchTTL
		if len(h.cands) == 0 {
			ttl = emptySearchTTL
		}
		if time.Since(h.at) < ttl {
			s.mu.Unlock()
			return h.cands
		}
	}
	s.mu.Unlock()
	var (
		mu    sync.Mutex
		all   []Candidate
		wg    sync.WaitGroup
		fails int
	)
	ps := s.providers(c)
	for _, p := range ps {
		wg.Add(1)
		go func(p Provider) {
			defer wg.Done()
			cs, err := p.Search(ctx, q, l)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				fails++
				slog.Warn("subtitle search failed", "provider", p.Name(), "title", q.Title, "lang", l.Code1, "err", err)
				return
			}
			all = append(all, cs...)
		}(p)
	}
	wg.Wait()
	rank(all, q.Release, c.HearingImpaired)
	if ctx.Err() == nil && fails < len(ps) { // a total failure is not remembered
		s.mu.Lock()
		if s.searches == nil || len(s.searches) >= maxSearches {
			s.searches = map[string]searchHit{}
		}
		s.searches[key] = searchHit{all, time.Now()}
		s.mu.Unlock()
	}
	return all
}

// Fetch makes sure the title has a subtitle in each wanted language,
// downloading the best match for the playing release when it has none.
// embedded are the languages the release already carries.
func (s *Service) Fetch(ctx context.Context, q Query, embedded []string) ([]Sidecar, error) {
	have := s.Cached(q)
	if !s.Enabled() || q.IMDbID == "" && q.TVDBID == 0 {
		return have, nil
	}
	c := s.Settings()
	var errs []error
	for _, l := range s.wanted(c, embedded) {
		if hasLang(have, l, q.Release) {
			continue
		}
		sc, err := s.download(ctx, c, q, l)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if sc != nil {
			have = append(have, *sc)
		}
	}
	return s.Cached(q), errors.Join(errs...)
}

// Found are the wanted languages with no subtitle saved for this release
// that the last search found subtitles for: Fetch would download one. No
// network call; nothing when nothing was searched yet. Subtitles from a
// provider that is not handing out downloads now do not count: players
// would list the language and get nothing.
func (s *Service) Found(q Query, embedded []string) []lang.Language {
	if !s.Enabled() || q.IMDbID == "" && q.TVDBID == 0 {
		return nil
	}
	have := s.Cached(q)
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []lang.Language
	for _, l := range s.wanted(s.Settings(), embedded) {
		if hasLang(have, l, q.Release) {
			continue
		}
		for _, o := range q.orders() {
			h, ok := s.searches[titleKey(o)+"|"+l.Code1+"|"+o.Release]
			if ok && time.Since(h.at) < searchTTL && slices.ContainsFunc(h.cands, Candidate.available) {
				out = append(out, l)
				break
			}
		}
	}
	return out
}

// hasLang reports a subtitle in the language made for this release.
func hasLang(have []Sidecar, l lang.Language, release string) bool {
	for _, h := range have {
		if h.Lang.Code1 == l.Code1 && h.For == release {
			return true
		}
	}
	return false
}

func (s *Service) download(ctx context.Context, c config.Subtitles, q Query, l lang.Language) (*Sidecar, error) {
	found, cands := s.searchOrders(ctx, c, q, l)
	var errs []error
	tried := 0
	for _, cand := range cands {
		if tried >= triesPerLang {
			break
		}
		tried++
		if cand.Lang.Code1 == "" {
			cand.Lang = l
		}
		sc, err := s.take(ctx, q, found, cand)
		if errors.Is(err, errQuota) {
			tried-- // not this subtitle's fault: try the next provider's
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		return sc, nil
	}
	if len(cands) == 0 {
		return nil, nil
	}
	return nil, errors.Join(errs...)
}

// take downloads one candidate found searching with found (q's numbering
// that found it) and saves it as q's subtitle in its language.
func (s *Service) take(ctx context.Context, q, found Query, cand Candidate) (*Sidecar, error) {
	raw, err := cand.fetch(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", cand.Provider, err)
	}
	srt, err := normalize(raw, cand.Lang.Code1, found.Season, found.Episode)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", cand.Provider, err)
	}
	sc := Sidecar{Lang: cand.Lang, Provider: cand.Provider, Release: cand.Release, For: q.Release, HI: cand.HI, At: time.Now()}
	if err := s.save(q, &sc, srt); err != nil {
		return nil, err
	}
	slog.Info("subtitle downloaded", "title", q.Title, "episode", episodeLabel(found), "lang", cand.Lang.Code1, "provider", cand.Provider, "subtitle", cand.Release, "for", q.Release)
	return &sc, nil
}

// FetchLanguage downloads a subtitle in one language for q, whatever the
// wanted languages and the file's own tracks are: a player picked the
// file's own track in that language, which it cannot be given in time
// (reading it out of a remote file means reading all of it). A subtitle
// already saved for this release is returned without a download; nil
// when no provider has one.
func (s *Service) FetchLanguage(ctx context.Context, q Query, code string) (*Sidecar, error) {
	l, ok := lang.Find(code)
	c := s.Settings()
	if !ok || !c.AnyProvider() || q.IMDbID == "" && q.TVDBID == 0 {
		return nil, nil
	}
	for _, h := range s.Cached(q) {
		if h.Lang.Code1 == l.Code1 && h.For == q.Release {
			return &h, nil
		}
	}
	return s.download(ctx, c, q, l)
}

// Upload saves a subtitle file the owner uploaded (Plex Web's Upload
// Subtitles) as q's in language code: SRT, WebVTT or ASS, any encoding. It
// replaces the one saved in that language for this release.
func (s *Service) Upload(q Query, code, name string, data []byte) (*Sidecar, error) {
	l, ok := lang.Find(code)
	if !ok {
		return nil, fmt.Errorf("unknown language %q", code)
	}
	if q.IMDbID == "" && q.TVDBID == 0 {
		return nil, errors.New("the title has no IMDb or TheTVDB id to keep subtitles under")
	}
	srt, err := normalize(data, l.Code1, q.Season, q.Episode)
	if err != nil {
		return nil, err
	}
	sc := Sidecar{Lang: l, Provider: "Uploaded", Release: name, For: q.Release, At: time.Now()}
	if err := s.save(q, &sc, srt); err != nil {
		return nil, err
	}
	slog.Info("subtitle uploaded", "title", q.Title, "lang", l.Code1, "file", name, "for", q.Release)
	return &sc, nil
}

// Remove deletes the saved subtitle at path (one Cached listed for q).
func (s *Service) Remove(q Query, path string) error {
	for _, sc := range s.Cached(q) {
		if sc.Path == path {
			_ = os.Remove(strings.TrimSuffix(path, ".srt") + ".json")
			return os.Remove(path)
		}
	}
	return os.ErrNotExist
}

// Offer is a subtitle a viewer may pick from Plex's subtitle search.
type Offer struct {
	Candidate
	found Query // the numbering that found it
}

// Offers searches one language for Plex's subtitle search: the ranked
// subtitles that can be downloaded now. Searches are shared with Play's.
func (s *Service) Offers(ctx context.Context, q Query, code string) []Offer {
	l, ok := lang.Find(code)
	c := s.Settings()
	if !ok || !c.AnyProvider() || q.IMDbID == "" && q.TVDBID == 0 {
		return nil
	}
	found, cands := s.searchOrders(ctx, c, q, l)
	var out []Offer
	for _, cand := range cands {
		if cand.available() {
			if cand.Lang.Code1 == "" {
				cand.Lang = l
			}
			out = append(out, Offer{Candidate: cand, found: found})
		}
	}
	return out
}

// Take downloads an offer the viewer picked; it replaces the subtitle in
// its language saved for this release.
func (s *Service) Take(ctx context.Context, q Query, o Offer) (*Sidecar, error) {
	if o.fetch == nil {
		return nil, errors.New("not a subtitle search result")
	}
	return s.take(ctx, q, o.found, o.Candidate)
}

// --- storage ---------------------------------------------------------------

var unsafeName = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func titleKey(q Query) string {
	id := q.IMDbID
	if id == "" {
		id = fmt.Sprintf("tvdb%d", q.TVDBID)
	}
	if q.IsEpisode() {
		id += fmt.Sprintf("_s%02de%02d", q.Season, q.Episode)
	}
	return unsafeName.ReplaceAllString(id, "_")
}

func releaseHash(r string) string {
	sum := sha1.Sum([]byte(strings.ToLower(r)))
	return hex.EncodeToString(sum[:])[:10]
}

func (s *Service) save(q Query, sc *Sidecar, srt []byte) error {
	dir := filepath.Join(s.Dir, titleKey(q))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	base := filepath.Join(dir, sc.Lang.Code1+"-"+releaseHash(sc.For))
	sc.Path = base + ".srt"
	if err := fsutil.WriteFile(sc.Path, srt, 0o644); err != nil {
		return err
	}
	meta, err := json.Marshal(sc)
	if err != nil {
		return err
	}
	return fsutil.WriteFile(base+".json", meta, 0o644)
}

// Cached lists the subtitles kept for a title, without any network call:
// per language, the one made for the release playing, else the newest.
func (s *Service) Cached(q Query) []Sidecar {
	if s.Dir == "" || q.IMDbID == "" && q.TVDBID == 0 {
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(s.Dir, titleKey(q), "*.json"))
	byLang := map[string]Sidecar{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var sc Sidecar
		if json.Unmarshal(raw, &sc) != nil {
			continue
		}
		sc.Path = strings.TrimSuffix(f, ".json") + ".srt" // the data folder may have moved
		if _, err := os.Stat(sc.Path); err != nil {
			continue
		}
		cur, ok := byLang[sc.Lang.Code1]
		if !ok || (sc.For == q.Release && cur.For != q.Release) || (sc.For == q.Release) == (cur.For == q.Release) && sc.At.After(cur.At) {
			byLang[sc.Lang.Code1] = sc
		}
	}
	var out []Sidecar
	for _, code := range s.Settings().Languages {
		if l, ok := lang.Find(code); ok {
			if sc, ok := byLang[l.Code1]; ok {
				out = append(out, sc)
				delete(byLang, l.Code1)
			}
		}
	}
	rest := make([]Sidecar, 0, len(byLang))
	for _, sc := range byLang {
		rest = append(rest, sc)
	}
	sort.Slice(rest, func(i, j int) bool { return rest[i].Lang.Code1 < rest[j].Lang.Code1 })
	return append(out, rest...)
}

// --- ranking ---------------------------------------------------------------

var (
	groupRe   = regexp.MustCompile(`-([A-Za-z0-9]+)(?:\.[a-z0-9]{2,4})?$`)
	sourceRe  = regexp.MustCompile(`(?i)\b(blu-?ray|bdrip|brrip|remux|web-?dl|webrip|web|hdtv|dvdrip|hdrip)\b`)
	resRe     = regexp.MustCompile(`(?i)\b(2160p|1080p|720p|576p|480p)\b`)
	serviceRe = regexp.MustCompile(`(?i)\b(amzn|nf|dsnp|atvp|hmax|max|hulu|pcok|pmtp|stan|it)\b`)
)

func norm(s string) string {
	return strings.ToLower(strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(strings.TrimSpace(s)))
}

func firstMatch(re *regexp.Regexp, s string) string {
	m := re.FindStringSubmatch(s)
	if m == nil {
		return ""
	}
	return strings.ToLower(strings.ReplaceAll(m[1], "-", ""))
}

func sourceKind(s string) string {
	switch firstMatch(sourceRe, s) {
	case "bluray", "bdrip", "brrip", "remux":
		return "bluray"
	case "webdl", "web":
		return "webdl"
	case "webrip":
		return "webrip"
	case "hdtv":
		return "hdtv"
	case "dvdrip":
		return "dvd"
	}
	return ""
}

// score: same release first, then group, source, service and resolution;
// SDH by preference; forced-only subtitles last; popularity breaks ties.
func score(c Candidate, release, hi string) float64 {
	sc := 0.0
	for _, r := range strings.Split(c.Release, " / ") {
		v := 0.0
		if release != "" && norm(r) != "" && (norm(r) == norm(release) || strings.Contains(norm(release), norm(r)) && len(norm(r)) > 12) {
			v += 100
		}
		if g := firstMatch(groupRe, release); g != "" && g == firstMatch(groupRe, r) {
			v += 40
		}
		if k := sourceKind(release); k != "" && k == sourceKind(r) {
			v += 20
		}
		if s := firstMatch(serviceRe, release); s != "" && s == firstMatch(serviceRe, r) {
			v += 10
		}
		if p := firstMatch(resRe, release); p != "" && p == firstMatch(resRe, r) {
			v += 5
		}
		sc = math.Max(sc, v)
	}
	switch {
	case hi == "prefer" && c.HI:
		sc += 15
	case hi == "avoid" && c.HI:
		sc -= 30
	}
	if c.Forced {
		sc -= 60
	}
	sc += math.Min(8, math.Log10(float64(c.Downloads)+1)*2.5)
	return sc
}

func rank(cs []Candidate, release, hi string) {
	for i := range cs {
		cs[i].Score = score(cs[i], release, hi)
	}
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].Score > cs[j].Score })
}

// episodeLabel is "S02E03" for an episode, "" for a film.
func episodeLabel(q Query) string {
	if !q.IsEpisode() {
		return ""
	}
	return fmt.Sprintf("S%02dE%02d", q.Season, q.Episode)
}
