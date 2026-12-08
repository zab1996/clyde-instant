package rank

import (
	"fmt"
	"math"
	"regexp"
	"strings"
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
	notLetterRe      = regexp.MustCompile(`[^a-z]`)
	dragonBallWords  = []string{"z", "gt", "super", "kai", "daima", "1986", "1989", "1996", "2009", "2015", "2024"}
	titleFiller      = map[string]bool{"the": true, "a": true, "an": true, "and": true, "amp": true, "of": true, "in": true, "on": true, "to": true}
	countryCodeMap   = map[string]string{"gb": "UK", "us": "US", "au": "AU", "ca": "CA", "nz": "NZ"}
	f1RoundRe        = regexp.MustCompile(`\br\d+\b`)
	wrappedRe        = mustRe(`^\s*[\[(]\s*(?<inner>[^\[\]()]+?)\s*[\])][\s._-]*$`)
	leadingTagsRe    = mustRe(`^(?:\s*\[[^\]]*\])+\s*`)
	titleEndRe       = mustRe(`(?i)(?:^|[\s._-])(?:s\d{1,2}(?:[\s._-]*e\d{1,3})?|season[\s._-]*\d|\d{1,2}x\d{1,3}|(?:19|20)\d{2}|\d{3,4}p)(?=$|[\s._\-\])])`)
	titleCutRe       = mustRe(`[\s._\-\[\]()]+`)
)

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
	bestSim := max(mainSim, bestAlias, translatedSim, parenSim)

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

// episodeGate keeps a release that holds the wanted episode: that exact
// episode (or a multi-episode file containing it), a pack of its season,
// or a complete-series pack. It sets Pack and NumItems. This is a
// simplified stand-in for cli_debrid's episode path, not a port of it.
