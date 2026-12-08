package rank

import (
	"fmt"
	"github.com/zab1996/clyde-instant/internal/epmatch"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// Port of cli_debrid scraper/functions/filter_results.py:filter_results,
// movie path. Rejection reasons are cli_debrid's strings, so the golden tests
// can compare them exactly.

// FilterQuery is what filter_results is told about the wanted movie.
type FilterQuery struct {
	Title           string
	Year            int // 0: unknown
	Runtime         int // minutes
	Genres          []string
	IMDbID          string
	Aliases         []string            // matching_aliases
	APIAliases      map[string][]string // direct_api aliases (+ original_title)
	TranslatedTitle string
	// LanguageCodes are the country codes PTT finds in the title and its
	// aliases (filter_results' "detected_codes_in_original").
	LanguageCodes []string
	// Episode, when set, makes this an episode request: Title is the show,
	// Runtime the episode's length.
	Episode *EpisodeTarget
}

// EpisodeTarget is the episode wanted and how many episodes each season
// has (for sizing packs per episode).
type EpisodeTarget struct {
	Season, Episode int
	SeasonCounts    map[int]int
	Anime           bool
	Absolute        int // anime: episode counted from the start of the show
}

// Settings are the global Scraping settings filter_results reads.
type Settings struct {
	FilterTrash  bool // filter_trash_releases (default true)
	DisableAdult bool // disable_adult

	// ExactTitlePasses lets a release whose parsed title is exactly the
	// searched title pass the similarity threshold. cli_debrid lacks this:
	// titles under 5 characters need similarity 1.0, which a long release
	// name can never reach (the length penalty caps it at 0.97), so Up,
	// Her, RRR, 1917 and Dune never match there. Off in parity tests.
	ExactTitlePasses bool
}

// Candidate carries the scraper fields filtering needs beyond a Release.
type Candidate struct {
	*Release
	RawSizeGB   float64 // the scraper's size before filtering
	ScraperType string
	Protocol    string // "nzb" for usenet results
	// SizePerFile: the scraper's size is already the wanted file's
	// (Torrentio pointing inside a pack), so packs are not divided.
	SizePerFile bool
	// File is the file inside the torrent the scraper pointed at, when
	// known (Torrentio's second line); used only to recognise the episode.
	File          string
	Reason        string // "" when the release passed
	Parenthesized string
	SeasonInfo    SeasonEpisodeInfo
}

type SeasonEpisodeInfo struct {
	Seasons    []any
	Episodes   []any
	SeasonPack string
}

var (
	simpleRe         = regexp.MustCompile(`[^a-z0-9]`)
	titleWordSplitRe = regexp.MustCompile(`[^a-z0-9]+`)
	dragonBallWords  = []string{"z", "gt", "super", "kai", "daima", "1986", "1989", "1996", "2009", "2015", "2024"}
	titleFiller      = map[string]bool{"the": true, "a": true, "an": true, "and": true, "amp": true, "of": true, "in": true, "on": true, "to": true}
	countryCodeMap   = map[string]string{"gb": "UK", "us": "US", "au": "AU", "ca": "CA", "nz": "NZ"}
	f1RoundRe        = regexp.MustCompile(`\br\d+\b`)
	wrappedRe        = mustRe(`^\s*[\[(]\s*(?<inner>[^\[\]()]+?)\s*[\])][\s._-]*$`)
	leadingTagsRe    = mustRe(`^(?:\s*\[[^\]]*\])+\s*`)
	titleEndRe       = mustRe(`(?i)(?:^|[\s._-])(?:s\d{1,2}(?:[\s._-]*e\d{1,3})?|season[\s._-]*\d|\d{1,2}x\d{1,3}|(?:19|20)\d{2}|\d{3,4}p)(?=$|[\s._\-\])])`)
	titleCutRe       = mustRe(`[\s._\-\[\]()]+`)
)

var adultTerms = []string{
	"xxx", "porn", "hentai", "brazzers", "playboy", "penthouse",
	"bangbros", "naughtyamerica", "blacked", "tushy", "vixen", "pornhub",
	"xvideos", "xhamster", "redtube", "youporn", "eporner", "xnxx", "spankbang",
	"pornhd", "xmovies", "beeg", "porntrex", "chaturbate", "myfreecams",
	"cam4", "camsoda", "livejasmin", "streamate", "stripchat", "bongacams",
	"adultfriendfinder", "fling", "ashleymadison", "seekingarrangement",
	"onlyfans", "manyvids", "clips4sale", "pornhubpremium", "brazzersnetwork",
	"realitykings", "mofos", "digitalplayground", "twistys", "evilangel", "kink",
	"gfrevenge", "puba", "fakehub", "naughtyamerica", "teamskeet", "bangbros",
	"blacked", "blackedraw", "tushy", "tushyraw", "vixen", "sweetsinner",
	"sweetheartvideo", "girlsway", "whiteghetto", "devilsfilm", "peternorth",
	"roccocontent", "julesjordan", "manuelferrara", "legalpornonetwork", "vivid",
	"wickedpictures", "hustler", "penthouse", "playboy", "playboyplus", "adulttime",
	"brazzers", "realitykings", "mofos", "digitalplayground", "fakehub",
}

var adultRe = regexp.MustCompile(`(?i)` + strings.Join(adultTerms, "|"))

// pyFloat formats a float like Python's str(float): 0.8, 1.0, inf.
func pyFloat(f float64) string {
	if math.IsInf(f, 1) {
		return "inf"
	}
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".e") {
		s += ".0"
	}
	return s
}

// pyIntList formats []int like Python's repr of a list: [1999, 2003].
func pyIntList(xs []int) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.Itoa(x)
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !pyDigit(r) {
			return false
		}
	}
	return true
}

func titleWords(normalized string) map[string]bool {
	out := map[string]bool{}
	for _, w := range titleWordSplitRe.Split(normalized, -1) {
		if w != "" && !isDigits(w) && !titleFiller[w] {
			out[w] = true
		}
	}
	return out
}

func sortedJoin(m map[string]bool) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sortStrings(keys)
	return strings.Join(keys, "")
}

// swapsATitleWord is _swaps_a_title_word.
func swapsATitleWord(parsed, target string) bool {
	pw, tw := titleWords(parsed), titleWords(target)
	if len(pw) == 0 || len(tw) == 0 {
		return false
	}
	letters := regexp.MustCompile(`[^a-z]`)
	if sortedJoin(pw) == sortedJoin(tw) || letters.ReplaceAllString(parsed, "") == letters.ReplaceAllString(target, "") {
		return false
	}
	unmatched := func(words, others map[string]bool) bool {
		for w := range words {
			found := false
			for o := range others {
				if w == o || Ratio(w, o) >= 85 {
					found = true
					break
				}
			}
			if !found {
				return true
			}
		}
		return false
	}
	return unmatched(pw, tw) && unmatched(tw, pw)
}

// insertsATitleWord is _inserts_a_title_word.
func insertsATitleWord(parsed, target string) bool {
	words := func(s string) []string {
		var out []string
		for _, w := range titleWordSplitRe.Split(s, -1) {
			if w != "" && !titleFiller[w] && !isDigits(w) {
				out = append(out, w)
			}
		}
		return out
	}
	p, t := words(parsed), words(target)
	if len(t) < 2 || len(p) <= len(t) {
		return false
	}
	var positions []int
	j := 0
	for _, w := range t {
		for j < len(p) && p[j] != w {
			j++
		}
		if j == len(p) {
			return false
		}
		positions = append(positions, j)
		j++
	}
	return positions[len(positions)-1]-positions[0]+1 > len(t)
}

// titleBeforeMarkers is ptt_parser.title_before_markers.
func titleBeforeMarkers(title string) string {
	name := title
	if m, _ := wrappedRe.FindStringMatch(title); m != nil {
		name = m.GroupByName("inner").String()
	}
	name, _ = leadingTagsRe.Replace(name, "", -1, 1)
	m, _ := titleEndRe.FindStringMatch(name)
	if m == nil {
		return ""
	}
	cut, _ := titleCutRe.Replace(string([]rune(name)[:m.Index]), " ", -1, -1)
	return strings.TrimSpace(cut)
}

func resolutionValue(res string) int {
	switch strings.ToLower(res) {
	case "2160p", "4k", "uhd":
		return 2160
	case "1440p", "qhd":
		return 1440
	case "1080p", "fhd":
		return 1080
	case "720p", "hd":
		return 720
	case "480p", "sd":
		return 480
	case "360p":
		return 360
	}
	return 0
}

func resolutionFilter(result, max, wanted string) bool {
	rv, mv := resolutionValue(result), resolutionValue(max)
	if rv == 0 && strings.ToLower(result) == "unknown" {
		rv = 480
	}
	if mv == 0 {
		return false
	}
	switch wanted {
	case "<=":
		return rv <= mv
	case "==":
		return rv == mv
	case ">=":
		return rv >= mv
	}
	return false
}

// calculateBitrate is file_processing.calculate_bitrate (kbps, 2 decimals).
func calculateBitrate(sizeGB float64, runtimeMinutes int) float64 {
	if sizeGB == 0 || runtimeMinutes == 0 {
		return 0
	}
	bits := sizeGB * 8 * 1024 * 1024 * 1024
	kbps := (bits / float64(runtimeMinutes*60)) / 1000
	return pyRound2(kbps)
}

// pyRound2 is round(x, 2) for the values bitrate and score totals take.
func pyRound2(x float64) float64 {
	r, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', 2, 64), 64)
	return r
}

// Filter applies filter_results' movie checks to each candidate, setting
// Reason on rejections, and returns the candidates that passed in order.
func Filter(cands []*Candidate, q FilterQuery, v Version, s Settings) []*Candidate {
	maxResolution := v.String("max_resolution", "2160p")
	resolutionWanted := v.String("resolution_wanted", "<=")
	minSize := v.Float("min_size_gb", 0.01)
	maxSize := v.Float("max_size_gb", math.Inf(1))
	if maxSize == 0 {
		maxSize = math.Inf(1)
	}
	filterIn := v.FilterPatterns("filter_in")
	filterOut := v.FilterPatterns("filter_out")
	enableHDR := v.Bool("enable_hdr", false)

	isAnime := false
	for _, g := range q.Genres {
		if strings.Contains(strings.ToLower(g), "anime") {
			isAnime = true
		}
	}
	nq := strings.ToLower(NormalizeTitle(q.Title))
	var nAliases []string
	for _, a := range q.Aliases {
		nAliases = append(nAliases, strings.ToLower(NormalizeTitle(a)))
	}
	nTranslated := ""
	if q.TranslatedTitle != "" {
		nTranslated = strings.ToLower(NormalizeTitle(q.TranslatedTitle))
	}

	baseThreshold := v.Float("similarity_threshold", 0.8)
	if isAnime {
		baseThreshold = math.Max(0.80, v.Float("similarity_threshold_anime", 0.60))
	}
	threshold := baseThreshold
	if !isAnime {
		switch l := len(nq); {
		case l < 5:
			threshold = 1.0
		case l < 6:
			threshold = 0.95
		case l < 8:
			threshold = 0.90
		case l < 10:
			threshold = 0.85
		}
	}

	shouldFilterLanguage := len(q.LanguageCodes) > 0
	expectedCode := ""
	if shouldFilterLanguage {
		expectedCode = q.LanguageCodes[0]
	}
	spanish := v.Bool("enable_spanish_episode_parsing", false)

	var kept []*Candidate
	for _, c := range cands {
		if reason := filterOne(c, q, v, s, filterState{
			nq: nq, nAliases: nAliases, nTranslated: nTranslated, threshold: threshold, isAnime: isAnime,
			shouldFilterLanguage: shouldFilterLanguage, expectedCode: expectedCode, spanish: spanish,
			maxResolution: maxResolution, resolutionWanted: resolutionWanted, enableHDR: enableHDR,
			minSize: minSize, maxSize: maxSize, filterIn: filterIn, filterOut: filterOut,
		}); reason != "" {
			c.Reason = reason
			continue
		}
		c.Reason = ""
		kept = append(kept, c)
	}
	return kept
}

type filterState struct {
	nq, nTranslated                 string
	nAliases                        []string
	threshold                       float64
	isAnime                         bool
	shouldFilterLanguage            bool
	expectedCode                    string
	spanish                         bool
	maxResolution, resolutionWanted string
	enableHDR                       bool
	minSize, maxSize                float64
	filterIn, filterOut             []FilterPattern
}

func filterOne(c *Candidate, q FilterQuery, v Version, s Settings, st filterState) string {
	original := c.Title
	p := c.Parsed
	isUFC := strings.Contains(strings.ToUpper(original), "UFC") && strings.Contains(strings.ToUpper(q.Title), "UFC")
	threshold := st.threshold
	if isUFC {
		threshold = 0.35
	}

	if s.FilterTrash && p.Trash {
		return "Marked as trash by parser"
	}

	nResult := strings.ToLower(NormalizeTitle(original))
	if p.Documentary {
		nResult += " documentary"
	}
	parsedTitle := p.Title
	if parsedTitle == "" {
		parsedTitle = titleBeforeMarkers(original)
	}
	nParsed := ""
	if parsedTitle != "" {
		nParsed = strings.ToLower(NormalizeTitle(parsedTitle))
	}
	nParen := ""
	if st.spanish && c.Parenthesized != "" {
		nParen = strings.ToLower(NormalizeTitle(c.Parenthesized))
	}
	simpleQuery := simpleRe.ReplaceAllString(st.nq, "")
	simpleResult := simpleRe.ReplaceAllString(nResult, "")
	simpleParsed := ""
	if nParsed != "" {
		simpleParsed = simpleRe.ReplaceAllString(nParsed, "")
	}
	simpleAgainst := func(target string) float64 {
		sim := float64(Ratio(simpleResult, target)) / 100
		if simpleParsed != "" {
			sim = math.Max(sim, float64(Ratio(simpleParsed, target))/100)
		}
		return sim
	}

	// Main title similarity.
	mainSet := float64(TokenSetRatio(nResult, st.nq)) / 100
	var mainSort, mainSim float64
	if nParsed != "" {
		mainSort = float64(TokenSortRatio(nParsed, st.nq)) / 100
		mainSim = (mainSet + mainSort) / 2
	} else {
		mainSort = mainSet
		mainSim = mainSet
	}
	qLen := len(st.nq)
	sortPenalty, setPenalty := false, false
	if nParsed != "" && float64(len(nParsed)) > float64(qLen)*1.5 {
		mainSort *= math.Max(0.3, float64(qLen)/float64(len(nParsed)))
		sortPenalty = true
	}
	if nParsed != "" && float64(len(nResult)) > float64(qLen)*3.0 {
		mainSet *= 0.9
		setPenalty = true
	}
	if nParsed != "" {
		mainSim = mainSet*0.3 + mainSort*0.7
		if len(nParsed) > len(st.nq)+3 {
			queryWords := setOf(strings.Split(st.nq, "."))
			var meaningful []string
			for w := range setOf(strings.Split(nParsed, ".")) {
				if queryWords[w] {
					continue
				}
				rs := []rune(w)
				if (len(rs) > 2 && !isDigits(w)) || (len(rs) == 1 && isAlpha(w) && contains([]string{"Z", "X", "V", "GT", "AF", "TV"}, strings.ToUpper(w))) {
					meaningful = append(meaningful, w)
				}
			}
			if len(meaningful) > 0 {
				penalty := 0.85
				if queryWords["dragon"] && queryWords["ball"] && anyIn(meaningful, dragonBallWords) {
					penalty = 0.3
				}
				mainSim *= penalty
			}
		}
	} else {
		mainSim = mainSet
	}
	if mainSim < 0.8 && !(setPenalty || sortPenalty) {
		mainSim = math.Max(mainSim, math.Min(simpleAgainst(simpleQuery), 0.95))
	}

	// matching_aliases.
	var aliasSims []float64
	for _, alias := range st.nAliases {
		var sim float64
		if nParsed != "" {
			sim = (float64(TokenSetRatio(nParsed, alias))/100 + float64(TokenSortRatio(nParsed, alias))/100) / 2
		} else {
			sim = float64(TokenSetRatio(st.nq, alias)) / 100
		}
		if sim < 0.8 {
			sim = math.Max(sim, math.Min(simpleAgainst(simpleRe.ReplaceAllString(alias, "")), 0.95))
		}
		comparison := len(st.nq)
		if nParsed != "" {
			comparison = len(nParsed)
		}
		if len(alias) > 0 && float64(len(alias)) > float64(comparison)*1.5 {
			sim *= math.Max(0.3, float64(comparison)/float64(len(alias)))
		}
		aliasSims = append(aliasSims, sim)
	}
	bestAlias := maxOf(aliasSims)

	translatedSim := 0.0
	if st.nTranslated != "" {
		set := float64(TokenSetRatio(nResult, st.nTranslated)) / 100
		if nParsed != "" {
			translatedSim = (set + float64(TokenSortRatio(nParsed, st.nTranslated))/100) / 2
		} else {
			translatedSim = set
		}
		if translatedSim < 0.8 {
			translatedSim = math.Max(translatedSim, math.Min(simpleAgainst(simpleRe.ReplaceAllString(st.nTranslated, "")), 0.95))
		}
		if tl := len(st.nTranslated); tl > 0 && float64(tl) > float64(len(st.nq))*1.5 {
			translatedSim *= math.Max(0.3, float64(len(st.nq))/float64(tl))
		}
	}

	parenSim := 0.0
	if nParen != "" {
		parenSim = (float64(TokenSetRatio(st.nq, nParen))/100 + float64(TokenSortRatio(st.nq, nParen))/100) / 2
	}
	bestSim := max(mainSim, bestAlias, translatedSim, parenSim)

	// Aliases from the metadata source.
	var apiSims []float64
	var apiNormalized []string
	for _, list := range q.APIAliases {
		for _, alias := range list {
			na := strings.ToLower(NormalizeTitle(alias))
			apiNormalized = append(apiNormalized, na)
			var sim float64
			if nParsed != "" {
				sim = (float64(TokenSetRatio(nParsed, na))/100 + float64(TokenSortRatio(nParsed, na))/100) / 2
			} else {
				sim = float64(TokenSetRatio(st.nq, na)) / 100
			}
			if sim < 0.8 {
				sim = math.Max(sim, math.Min(simpleAgainst(simpleRe.ReplaceAllString(na, "")), 0.95))
			}
			comparison := len(st.nq)
			if nParsed != "" {
				comparison = len(nParsed)
			}
			if len(na) > 0 && float64(comparison) > float64(len(na))*1.2 {
				sim *= math.Max(0.3, float64(len(na))/float64(comparison))
			} else if len(na) > 0 && sim > 0.7 && nParsed != "" {
				aliasWords, parsedWords := nonDigitWords(na), nonDigitWords(nParsed)
				onlyParsed, onlyAlias := minus(parsedWords, aliasWords), minus(aliasWords, parsedWords)
				dbVariant := aliasWords["dragon"] && aliasWords["ball"] && (anyIn(keys(onlyParsed), dragonBallWords) || anyIn(keys(onlyAlias), dragonBallWords))
				if dbVariant && (len(onlyParsed) > 0 || len(onlyAlias) > 0) {
					sim *= 0.2
				} else if len(onlyParsed) > 0 || len(onlyAlias) > 0 {
					sim *= 0.5
				}
			}
			apiSims = append(apiSims, sim)
		}
	}
	if len(apiSims) > 0 {
		aliasSims = append(aliasSims, apiSims...)
		bestAlias = maxOf(aliasSims)
	}
	bestSim = max(mainSim, bestAlias, translatedSim, parenSim)

	if st.isAnime && bestSim >= threshold {
		qChars, rChars := runeSet(strings.ReplaceAll(st.nq, ".", "")), runeSet(strings.ReplaceAll(nResult, ".", ""))
		common := 0
		for r := range qChars {
			if rChars[r] {
				common++
			}
		}
		charOverlap := 0.0
		if len(qChars) > 0 {
			charOverlap = float64(common) / float64(len(qChars))
		}
		qWords, rWords := nonEmpty(strings.Split(st.nq, ".")), nonEmpty(strings.Split(nResult, "."))
		matches := 0
		for _, qw := range qWords {
			for _, rw := range rWords {
				if qw == rw || (len(qw) > 3 && strings.Contains(rw, qw) && float64(len(qw))/float64(len(rw)) > 0.9) ||
					(len(rw) > 3 && strings.Contains(qw, rw) && float64(len(rw))/float64(len(qw)) > 0.9) {
					matches++
					break
				}
			}
		}
		wordMatch := 0.0
		if len(qWords) > 0 {
			wordMatch = float64(matches) / float64(len(qWords))
		}
		if charOverlap < 0.4 && wordMatch < 0.5 {
			return fmt.Sprintf("Anime title failed sanity check (char_overlap=%.2f, word_match=%.2f, similarity=%.2f)", charOverlap, wordMatch, bestSim)
		}
	}

	if !st.isAnime && !isUFC && nParsed != "" && threshold <= bestSim && bestSim < 0.9 {
		targets := append([]string{st.nq}, st.nAliases...)
		if st.nTranslated != "" {
			targets = append(targets, st.nTranslated)
		}
		targets = append(targets, apiNormalized...)
		var withWords []string
		for _, t := range targets {
			if len(titleWords(t)) > 0 {
				withWords = append(withWords, t)
			}
		}
		if len(withWords) > 0 {
			all := true
			for _, t := range withWords {
				if !swapsATitleWord(nParsed, t) {
					all = false
					break
				}
			}
			if all {
				return fmt.Sprintf("Different title: '%s' swaps a word of '%s' (similarity %.2f)", nParsed, st.nq, bestSim)
			}
		}
	}

	if !st.isAnime && !isUFC && nParsed != "" && bestSim >= threshold && insertsATitleWord(nParsed, st.nq) {
		aliasTitles := append(append([]string{}, st.nAliases...), apiNormalized...)
		spelled := false
		for _, a := range aliasTitles {
			if a != "" && Ratio(nParsed, a) >= 95 {
				spelled = true
				break
			}
		}
		if !spelled {
			return fmt.Sprintf("Different title: '%s' adds a word inside '%s'", nParsed, st.nq)
		}
	}

	if bestSim < threshold && !(s.ExactTitlePasses && nParsed != "" && nParsed == st.nq) {
		return fmt.Sprintf("Title similarity too low (best=%.2f < %s)", bestSim, pyFloat(threshold))
	}

	if st.isAnime {
		if r := dragonBallMismatch(st.nq, nResult, nParsed); r != "" {
			return r
		}
	}

	// Language codes.
	resultCode := ""
	if p.Country != "" {
		if m, ok := countryCodeMap[strings.ToLower(p.Country)]; ok {
			resultCode = m
		} else {
			resultCode = strings.ToUpper(p.Country)
		}
	}
	c.HasLanguageCodes, c.DetectedLanguageCodes, c.LanguageCodePenalty = false, nil, 0
	if st.shouldFilterLanguage {
		if resultCode != "" {
			if st.expectedCode != resultCode {
				return fmt.Sprintf("Language code mismatch: expected %s, found %s", st.expectedCode, resultCode)
			}
		} else {
			c.LanguageCodePenalty += -500
		}
	} else if resultCode != "" {
		c.HasLanguageCodes = true
		c.DetectedLanguageCodes = []string{resultCode}
		c.LanguageCodePenalty += -100
	}

	resolution := p.Resolution
	if resolution == "" {
		resolution = "Unknown"
	}
	if !resolutionFilter(resolution, st.maxResolution, st.resolutionWanted) {
		return fmt.Sprintf("Resolution mismatch (max: %s, wanted: %s)", st.maxResolution, st.resolutionWanted)
	}
	if !st.enableHDR && p.IsHDR {
		return "HDR content when HDR is disabled"
	}

	if q.Episode != nil {
		if reason := otherShowYear(c.Title, q.Title, q.Year); reason != "" {
			return reason
		}
		if reason := episodeGate(c, *q.Episode); reason != "" {
			return reason
		}
	} else if !isUFC {
		// "if parsed_year and year is not None": 0 and [] are falsy.
		if len(p.Years) > 0 && q.Year != 0 && !(!p.YearList && p.Years[0] == 0) {
			if p.YearList {
				if !anyNear(p.Years, q.Year) {
					return fmt.Sprintf("Year mismatch: %s (expected: %d)", pyIntList(p.Years), q.Year)
				}
			} else if abs(p.Years[0]-q.Year) > 1 {
				return fmt.Sprintf("Year mismatch: %d (expected: %d)", p.Years[0], q.Year)
			}
		}
		si := c.SeasonInfo
		if len(si.Seasons) > 0 || len(si.Episodes) > 0 || (si.SeasonPack != "" && si.SeasonPack != "N/A" && si.SeasonPack != "Unknown") {
			return "Detected season/episode/pack info for a movie request"
		}
	}

	// Size and bitrate, per episode for packs (a movie is one item).
	size := c.RawSizeGB
	if c.NumItems > 1 && !c.SizePerFile {
		size = pyRound2(size / float64(c.NumItems))
	}
	c.SizeGB = size
	c.BitrateK = 0
	if q.Runtime > 0 && size > 0 {
		c.BitrateK = calculateBitrate(size, q.Runtime)
	}
	if size < st.minSize {
		reason := fmt.Sprintf("%.2f GB", size)
		if size == 0 {
			reason = "unknown/unparseable"
		}
		return fmt.Sprintf("Size too small: %s (min: %s GB)", reason, pyFloat(st.minSize))
	}
	if size > st.maxSize {
		return fmt.Sprintf("Size too large: %.2f GB (max: %s GB)", size, pyFloat(st.maxSize))
	}
	minB := v.Float("min_bitrate_mbps", 0)
	maxB := v.Float("max_bitrate_mbps", math.Inf(1))
	if maxB == 0 {
		maxB = math.Inf(1)
	}
	if c.BitrateK > 0 {
		mbps := c.BitrateK / 1000
		if mbps < minB {
			return fmt.Sprintf("Bitrate too low: %.2f Mbps (min: %s Mbps)", mbps, pyFloat(minB))
		}
		if mbps > maxB {
			return fmt.Sprintf("Bitrate too high: %.2f Mbps (max: %s Mbps)", mbps, pyFloat(maxB))
		}
	}

	isNZB := c.Protocol == "nzb"
	applies := func(fp FilterPattern) bool {
		// Patterns for one debrid account are applied per account
		// (AccountAllows), not to the shared ranking.
		return !IsAccountSource(fp.Source) && !(fp.Source == "nzb" && !isNZB) && !(fp.Source == "debrid" && isNZB)
	}
	for _, fp := range st.filterOut {
		if !applies(fp) {
			continue
		}
		for _, f := range []string{original, c.Filename} {
			if f != "" && SmartSearch(fp.Pattern, f) {
				return "Matching filter_out pattern(s) before normalization: " + fp.Pattern
			}
		}
	}
	normFields := []string{strings.ToLower(NormalizeTitle(original)), ""}
	if c.Filename != "" {
		normFields[1] = strings.ToLower(NormalizeTitle(c.Filename))
	}
	matching := func(patterns []FilterPattern) []string {
		var out []string
		for _, fp := range patterns {
			if !applies(fp) {
				continue
			}
			for _, f := range normFields {
				if f != "" && SmartSearch(fp.Pattern, f) {
					out = append(out, fp.Pattern)
					break
				}
			}
		}
		return out
	}
	if m := matching(st.filterOut); len(m) > 0 {
		return "Matching filter_out pattern(s) after normalization: " + strings.Join(m, ", ")
	}
	var applicableIn []FilterPattern
	for _, fp := range st.filterIn {
		if fp.Source == "both" || (fp.Source == "nzb" && isNZB) || (fp.Source == "debrid" && !isNZB) {
			applicableIn = append(applicableIn, fp)
		}
	}
	if len(applicableIn) > 0 && len(matching(applicableIn)) == 0 {
		return "Not matching any filter_in patterns (post-normalization)"
	}

	if s.DisableAdult {
		for _, f := range []string{original, c.Filename} {
			if f != "" && adultRe.MatchString(f) {
				return "Adult content filtered"
			}
		}
	}

	if q.IMDbID == "tt16311594" {
		lower := strings.ToLower(original)
		movieTerms := []string{"the movie", "il film", "la película", "la pelicula", "película", "pelicula"}
		hasMovie := anySubstring(lower, movieTerms)
		if anySubstring(lower, f1RaceTerms) && !hasMovie {
			return "F1 race content filtered out for movie search"
		}
		if f1RoundRe.MatchString(lower) && !hasMovie {
			return "F1 round content filtered out for movie search"
		}
	}
	return ""
}

var f1RaceTerms = []string{
	"race", "grand prix", "round", "fp", "qualifying", "sprint", "testing",
	"pre-race", "post-race", "pre-qualifying", "post-qualifying", "pre-sprint", "post-sprint",
	"weekend warm-up", "drivers press conference", "jolyon palmers analysis",
	"australian grand prix", "chinese grand prix", "japanese grand prix", "bahrain grand prix",
	"saudi arabian grand prix", "emilia romagna grand prix", "monaco grand prix", "spanish grand prix",
	"british grand prix", "belgian grand prix", "hungarian grand prix", "miami grand prix",
	"austrian grand prix", "dutch grand prix", "italian grand prix", "azerbaijan grand prix",
	"singapore grand prix", "united states grand prix", "mexico grand prix", "sao paulo grand prix",
	"las vegas grand prix", "qatar grand prix", "abu dhabi grand prix",
}

type dbSeries struct {
	name string
	ids  []string
}

var dragonBallSeries = []dbSeries{
	{"daima", []string{"dragon ball daima", "dragonball daima", "dbdaima", "ドラゴンボールdaima", "dragon ball daima 2024", "dragonball daima 2024"}},
	{"super", []string{"dragon ball super", "dragonball super", "dbs", "ドラゴンボールsuper", "dragon ball super 2015", "dragonball super 2015"}},
	{"kai", []string{"dragon ball kai", "dragonball kai", "dbkai", "ドラゴンボールkai", "dragon ball kai 2009", "dragonball kai 2009", "dragon ball z kai", "dragonball z kai", "dbz kai"}},
	{"gt", []string{"dragon ball gt", "dragonball gt", "dbgt", "ドラゴンボールgt", "dragon ball gt 1996", "dragonball gt 1996"}},
	{"z", []string{"dragon ball z", "dragonball z", "dbz", "ドラゴンボールz", "ドラゴンボールz", "dragon ball z 1989", "dragonball z 1989"}},
	{"original", []string{"dragon ball", "dragonball", "ドラゴンボール", "dragon ball 1986", "dragonball 1986"}},
}

// dragonBallMismatch is filter_results' Dragon Ball series check (anime).
// The ambiguity penalty it applies only changes a value that is not read
// again, so only the rejection matters.
// episodeGate keeps a release that holds the wanted episode: that exact
// episode (or a multi-episode file containing it), a pack of its season,
// or a complete-series pack. It sets Pack and NumItems. This is a
// simplified stand-in for cli_debrid's episode path, not a port of it.
// completeRe is "complete series" in the languages packs are named in.
var completeRe = regexpMust(`(?i)\b(complete|completa|completo|kompletna|komplett|int[eé]grale|compl[eè]te)\b`)

func episodeGate(c *Candidate, t EpisodeTarget) string {
	var seasons, episodes []int
	for _, s := range c.SeasonInfo.Seasons {
		if n, ok := s.(int); ok {
			seasons = append(seasons, n)
		}
	}
	for _, e := range c.SeasonInfo.Episodes {
		if n, ok := e.(int); ok {
			episodes = append(episodes, n)
		}
	}
	c.NumItems, c.Pack, c.FileMatch = 1, false, false
	// The scraper pointed at one file: if that file is the episode, the
	// release is that episode whatever the torrent's name says.
	if c.File != "" && (epmatch.Is(c.File, t.Season, t.Episode) || (t.Absolute > 0 && epmatch.IsAbsolute(c.File, t.Absolute))) {
		c.FileMatch = true
		return ""
	}
	if t.Anime && t.Absolute > 0 && containsInt(episodes, t.Absolute) && len(seasons) <= 1 {
		return "" // absolute numbering: "[Group] Show - 001"
	}
	complete := c.Parsed.Complete || completeRe.MatchString(c.Title)
	switch {
	case len(seasons) == 0 && len(episodes) == 0:
		if !complete {
			return "No season or episode info"
		}
		c.Pack, c.NumItems = true, 0
		for s, n := range t.SeasonCounts {
			if s > 0 {
				c.NumItems += n
			}
		}
	case len(seasons) > 0 && !containsInt(seasons, t.Season):
		return fmt.Sprintf("Season mismatch: %s (wanted %d)", pyIntList(seasons), t.Season)
	case len(episodes) > 0:
		if !containsInt(episodes, t.Episode) {
			return fmt.Sprintf("Episode mismatch: %s (wanted %d)", pyIntList(episodes), t.Episode)
		}
		if len(episodes) > 1 {
			c.Pack, c.NumItems = true, len(episodes)
		}
	default: // season pack(s)
		c.Pack, c.NumItems = true, 0
		for _, s := range seasons {
			c.NumItems += t.SeasonCounts[s]
		}
	}
	if c.NumItems < 1 {
		c.NumItems = 1
	}
	return ""
}

func dragonBallMismatch(nq, nResult, nParsed string) string {
	qn := strings.TrimSpace(strings.ReplaceAll(nq, ".", " "))
	rn := strings.TrimSpace(strings.ReplaceAll(nResult, ".", " "))
	pn := strings.TrimSpace(strings.ReplaceAll(nParsed, ".", " "))
	querySeries, resultSeries := "", ""
	for _, s := range dragonBallSeries {
		if anySubstring(qn, s.ids) {
			querySeries = s.name
			break
		}
	}
	for _, s := range dragonBallSeries {
		if anySubstring(rn, s.ids) || (pn != "" && anySubstring(pn, s.ids)) {
			resultSeries = s.name
			break
		}
	}
	if querySeries != "" && resultSeries != "" && querySeries != resultSeries {
		return fmt.Sprintf("Dragon Ball series mismatch: searching for %s, found %s", strings.ToUpper(querySeries), strings.ToUpper(resultSeries))
	}
	return ""
}

func anySubstring(s string, subs []string) bool {
	for _, x := range subs {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

func setOf(xs []string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func nonDigitWords(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Split(s, ".") {
		if w != "" && !isDigits(w) {
			m[strings.ToLower(w)] = true
		}
	}
	return m
}

func minus(a, b map[string]bool) map[string]bool {
	m := map[string]bool{}
	for k := range a {
		if !b[k] {
			m[k] = true
		}
	}
	return m
}

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func anyIn(xs, set []string) bool {
	for _, x := range xs {
		if contains(set, x) {
			return true
		}
	}
	return false
}

func maxOf(xs []float64) float64 {
	m := 0.0
	for i, x := range xs {
		if i == 0 || x > m {
			m = x
		}
	}
	return m
}

func isAlpha(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !pyLetter(r) {
			return false
		}
	}
	return true
}

func runeSet(s string) map[rune]bool {
	m := map[rune]bool{}
	for _, r := range s {
		m[r] = true
	}
	return m
}

func nonEmpty(xs []string) []string {
	var out []string
	for _, x := range xs {
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

func sortStrings(xs []string) { sort.Strings(xs) }

func pyLetter(r rune) bool { return unicode.IsLetter(r) }

func regexpMust(p string) *regexp.Regexp { return regexp.MustCompile(p) }

// Account sources scope a filter pattern to one debrid account; the names are
// debrid.Provider.Name() values. cli_debrid only has both/nzb/debrid.
var accountSources = map[string]bool{"realdebrid": true, "torbox": true, "alldebrid": true, "premiumize": true, "debridlink": true}

func IsAccountSource(s string) bool { return accountSources[s] }

// AccountAllows applies a Version's patterns scoped to one debrid account
// (source "realdebrid", "torbox"...) to a release: a matching filter_out, or
// filter_in patterns none of which match, rule the account out for it. Other
// accounts are unaffected. Matching is the same as filter_results': the raw
// name and filename first, then their normalized forms.
func AccountAllows(title, filename string, v Version, account string) (bool, string) {
	raw := []string{title, filename}
	norm := []string{strings.ToLower(NormalizeTitle(title)), ""}
	if filename != "" {
		norm[1] = strings.ToLower(NormalizeTitle(filename))
	}
	matches := func(p string, fields []string) bool {
		for _, f := range fields {
			if f != "" && SmartSearch(p, f) {
				return true
			}
		}
		return false
	}
	for _, fp := range v.FilterPatterns("filter_out") {
		if fp.Source == account && (matches(fp.Pattern, raw) || matches(fp.Pattern, norm)) {
			return false, "filter_out for " + account + ": " + fp.Pattern
		}
	}
	scopedIn, matched := 0, false
	for _, fp := range v.FilterPatterns("filter_in") {
		if fp.Source == account {
			scopedIn++
			matched = matched || matches(fp.Pattern, norm)
		}
	}
	if scopedIn > 0 && !matched {
		return false, "no filter_in for " + account + " matches"
	}
	return true, ""
}

var wordRe = regexp.MustCompile(`[\p{L}\p{N}]+`)

// otherShowYear rejects a release of another show with the same name: the
// title followed by a year that is not this show's ("Doctor Who 2023" for
// the 2005 show). Clyde does not check this; picking the wrong series plays
// a wrong episode, so here it is an error, not a preference.
func otherShowYear(release, title string, year int) string {
	if year == 0 {
		return ""
	}
	rel := wordRe.FindAllString(strings.ToLower(release), -1)
	want := wordRe.FindAllString(strings.ToLower(title), -1)
	if len(want) == 0 || len(rel) <= len(want) {
		return ""
	}
	for i, w := range want {
		if rel[i] != w {
			return ""
		}
	}
	next := rel[len(want)]
	if len(next) != 4 || (next[:2] != "19" && next[:2] != "20") {
		return ""
	}
	y, err := strconv.Atoi(next)
	if err != nil || y == year || y == year-1 || y == year+1 {
		return ""
	}
	return fmt.Sprintf("Another show with this name (%d, wanted %d)", y, year)
}
