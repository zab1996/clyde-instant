package rank

import (
	"strconv"
	"strings"

	ptt "github.com/MunifTanjim/go-ptt"
	"github.com/dlclark/regexp2"

	"github.com/zab1996/clyde-instant/internal/lru"
)

// ParseRelease reproduces cli_debrid's batch_parse_torrent_info wrapper
// around PTT (scraper/functions/file_processing.py) on top of go-ptt, a Go
// port of the same parser. TestParserMatchesCliDebrid measures how far
// go-ptt's output is from parsett 1.7.0 on the corpus.
//
// Parsing is most of the work of ranking, and the same names come back when a
// title is opened again, gets a fresh link or plays with a fallback Version, so
// answers are remembered. Callers must not change the slices in them.
func ParseRelease(title string) (Parsed, SeasonEpisodeInfo, string) {
	if x, ok := parses.Get(title); ok {
		return x.p, x.si, x.paren
	}
	p, si, paren := parseRelease(title)
	parses.Put(title, parse{p, si, paren}, 1)
	return p, si, paren
}

type parse struct {
	p     Parsed
	si    SeasonEpisodeInfo
	paren string
}

// parses remembers the last names parsed (a popular title has about 2,000).
var parses = lru.New[parse](20_000)

func parseRelease(title string) (Parsed, SeasonEpisodeInfo, string) {
	r := ptt.Parse(title)
	if r.Title == "" {
		if m, _ := wrappedRe.FindStringMatch(title); m != nil {
			if inner := ptt.Parse(m.GroupByName("inner").String()); inner.Title != "" {
				r = inner
			}
		}
	}

	clean := r.Title
	site := r.Site
	if site == "" {
		if m, _ := sitePrefixRe.FindStringMatch(clean); m != nil {
			site = strings.TrimSpace(m.GroupByNumber(1).String())
			clean, _ = sitePrefixRe.Replace(clean, "", -1, -1)
		}
	}
	if site != "" && strings.HasPrefix(strings.ToLower(clean), strings.ToLower(site)) {
		if re := pyRegexp(`^`+regexp2.Escape(site)+`\s*-?\s*`, true); re != nil {
			clean, _ = re.Replace(clean, "", -1, -1)
		}
	}
	if ok, _ := sitePrefixRe.MatchString(clean); ok {
		clean, _ = sitePrefixRe.Replace(clean, "", -1, -1)
	}

	resolution := r.Resolution
	switch resolution {
	case "":
		resolution = "Unknown"
	case "4k":
		resolution = "2160p" // parsett reports 4K releases as 2160p
	}
	// parsett keeps multi/dual audio and multi-subs out of languages.
	var languages []string
	for _, l := range r.Languages {
		if l != "multi subs" && l != "multi audio" && l != "dual audio" {
			languages = append(languages, l)
		}
	}
	p := Parsed{
		Title:          clean,
		Resolution:     resolution,
		ResolutionRank: resolutionRank(resolution),
		IsHDR:          len(r.HDR) > 0,
		Languages:      languages,
		Trash:          isTrash(title),
		Country:        country(title),
		Documentary:    r.Documentary,
		Complete:       r.Complete,
		// cli_debrid's wrapper drops PTT's dubbed flag (it is never copied
		// into parsed_info), so the ranker always sees False.
		Dubbed: false,
	}
	// go-ptt reports ranges ("1968-2009"); parsett keeps the first year.
	if first, _, _ := strings.Cut(r.Year, "-"); first != "" {
		if y, err := strconv.Atoi(strings.TrimSpace(first)); err == nil {
			p.Years = []int{y}
		}
	}

	// torrent_season / torrent_episode: the first of each, for scoring.
	if len(r.Seasons) > 0 {
		n := r.Seasons[0]
		p.Season = &n
	}
	if len(r.Episodes) > 0 {
		n := r.Episodes[0]
		p.Episode = &n
	}

	// detect_season_episode_info, without PTT's "complete" (the wrapper
	// does not pass it through).
	si := SeasonEpisodeInfo{SeasonPack: "Unknown"}
	seasons, episodes := uniqueSorted(r.Seasons), r.Episodes
	switch {
	case len(r.Seasons) > 1:
		si.SeasonPack, si.Seasons = joinInts(seasons), toAny(seasons)
	case len(r.Seasons) == 1:
		si.SeasonPack, si.Seasons = strconv.Itoa(r.Seasons[0]), toAny(r.Seasons)
	case len(episodes) > 0:
		si.SeasonPack, si.Seasons = "1", []any{1}
	}
	if len(r.Seasons) > 0 && len(episodes) == 0 {
		si.SeasonPack = joinInts(seasons)
	}
	if len(episodes) > 0 {
		si.Episodes = toAny(episodes)
		if len(episodes) == 1 {
			if len(si.Seasons) == 0 {
				si.Seasons = []any{1}
			}
			si.SeasonPack = "N/A"
		}
	}

	// batch_parse_torrent_info does not carry parenthesized_title (only
	// parse_with_ptt adds it), so filter_results never sees one.
	paren := ""
	return p, si, paren
}

var (
	sitePrefixRe = mustRe(`(?i)^(www\s+\S+\s+\S+|www\.\S+\.\S+|[a-zA-Z0-9]+\s*\.\s*[a-zA-Z]+)\s*-\s*`)
)

func resolutionRank(res string) int {
	switch strings.ToLower(res) {
	case "4k", "2160p":
		return 4
	case "1080p", "1080i":
		return 3
	case "720p":
		return 2
	case "576p", "480p", "sd":
		return 1
	}
	return 0
}

// parsett's trash and country handlers (PTT/handlers.py), which go-ptt
// does not have; applied to the whole release name.
var (
	trashRes = []*regexp2.Regexp{
		mustRe(`(?i)\b(?:H[DQ][ .-]*)?CAM(?!.?(S|E|\()\d+)(?:H[DQ])?(?:[ .-]*Rip|Rp)?\b`),
		mustRe(`(?i)\b(?:H[DQ][ .-]*)?S[ \.\-]print\b`),
		mustRe(`(?i)\b(?:HD[ .-]*)?T(?:ELE)?(C|S)(?:INE|YNC)?(?:Rip)?\b`),
		mustRe(`(?i)\bPre.?DVD(?:Rip)?\b`),
		mustRe(`(?i)\b(?:DVD?|BD|BR|HD)?[ .-]*Scr(?:eener)?\b`),
		mustRe(`(?i)\bDVB[ .-]*(?:Rip)?\b`),
		mustRe(`(?i)\bSAT[ .-]*Rips?\b`),
		mustRe(`(?i)\bLeaked\b`),
		mustRe(`(?i)threesixtyp`),
		mustRe(`(?i)\bR5|R6\b`),
		mustRe(`(?i)\bDeleted.*Scenes?\b`),
		mustRe(`(?i)\bHQ.?(Clean)?.?(Aud(io)?)?\b`),
		mustRe(`(?i)acesse o original`),
	}
	countryRe = mustRe(`\b(US|UK|AU|NZ|CA)\b`)
)

func isTrash(title string) bool {
	for _, re := range trashRes {
		if reSearch(re, title) {
			return true
		}
	}
	return false
}

func country(title string) string {
	if m, _ := countryRe.FindStringMatch(title); m != nil {
		return m.GroupByNumber(1).String()
	}
	return ""
}

func uniqueSorted(xs []int) []int {
	seen := map[int]bool{}
	var out []int
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func joinInts(xs []int) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.Itoa(x)
	}
	return strings.Join(parts, ",")
}

func toAny(xs []int) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}
