package rank

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/dlclark/regexp2"
)

// Port of cli_debrid scraper/functions/rank_results.py:rank_result_key,
// movie path. Additions happen in the same order as the Python so totals
// (and therefore tie-breaks) are bit-for-bit the same.

// Parsed is the subset of PTT's parse that filtering and ranking read.
type Parsed struct {
	Title          string   `json:"title"`
	Years          []int    `json:"-"` // PTT gives an int or a list
	YearList       bool     `json:"-"` // the year came as a list
	Season         *int     `json:"-"`
	Episode        *int     `json:"-"`
	Resolution     string   `json:"resolution"`
	ResolutionRank int      `json:"resolution_rank"`
	IsHDR          bool     `json:"is_hdr"`
	Languages      []string `json:"languages"`
	Dubbed         bool     `json:"dubbed"`
	Country        string   `json:"country"`
	Trash          bool     `json:"trash"`
	Documentary    bool     `json:"documentary"`
	Complete       bool     `json:"-"` // "Complete Series" and the like
}

// Release is one scraped release as filter_results leaves it.
type Release struct {
	Title      string // original release name
	Parsed     Parsed
	SizeGB     float64
	BitrateK   float64 // kbps, from filter_results
	Filename   string
	BingeGroup string

	Scraper, ScraperInstance, Source string
	ScraperPriority                  float64
	MediaCountry                     string

	HasLanguageCodes      bool
	DetectedLanguageCodes []string
	LanguageCodePenalty   float64 // mismatch + missing + unexpected

	IsAnime bool // set on anime results; exempts them from the movie/TV check

	// Pack is set by the episode filter for season/series packs; NumItems
	// is how many episodes the release holds (1 for a single episode).
	Pack     bool
	NumItems int
	// FileMatch: the file the scraper pointed at is the wanted episode.
	FileMatch bool

	// AudioLanguages overrides rank_results._audio_languages when non-nil.
	AudioLanguages []string
	Score          Breakdown
}

// Query is what the ranker knows about the wanted title.
type Query struct {
	Title             string
	Year              int // 0: unknown
	PreferredLanguage string
	TranslatedTitle   string
	OriginalLanguage  string
	// Season and Episode are set for an episode request (rank_result_key's
	// content_type "episode", single-episode search: multi=False).
	Season, Episode int
}

func (q Query) isEpisode() bool { return q.Season > 0 || q.Episode > 0 }

// Breakdown mirrors rank_result_key's score_breakdown (unrounded).
type Breakdown struct {
	Similarity, Resolution, HDR, Size, Bitrate, Country, Language, YearMatch float64
	PreferredFilter, ContentType, LanguageCodePenalty                        float64
	ForeignLanguagePenalty, ExtraAudioBonus, AudioDescriptionPenalty         float64
	ScraperPriority, VersionScraperPriority                                  float64
	SeasonMatch, EpisodeMatch, Pack                                          float64 // episodes only
	Total                                                                    float64
	yearMatch                                                                float64
}

var (
	multiAudioRe       = mustRe(`(?i)\b(?:multi|dual)\b(?![ ._-]?subs?\b)|(?<!web[ ._-])\bdl\b`)
	dualAudioRe        = mustRe(`(?i)\bdual\b(?![ ._-]?subs?\b)`)
	audioDescriptionRe = mustRe(`(?i)audio[\s._-]*descri(?:ption|bed)|descriptive[\s._-]+audio|described[\s._-]+video`)
	subtitleTagRe      = mustRe(`(?i)\b(?:[a-z]{1,6}subs?|subs?[a-z]{2,8}|vost[a-z]*|nordic)\b|\b(?:[a-z]+[ ._-])?sub(?:s|bed)?(?:[ ._-][a-z]+)?\b`)
	titleWordRe        = mustRe(`[^\W_]+`)
	movieEpisodeRe     = mustRe(`(?i)(s\d{2}|e\d{2}|season|episode)`)
	yearRangeRe        = regexpMust(`\[(\d{4}).*?(\d{4})\]`)
)

const extraAudioBonusCap = 50.0

// releaseTags is _release_tags: the release name minus its leading title
// words, so a title like "Dual Survival" isn't read as a DUAL release.
func releaseTags(torrentTitle, extractedTitle string) string {
	words := countMatches(titleWordRe, extractedTitle)
	if words == 0 {
		return torrentTitle
	}
	re := pyRegexp(fmt.Sprintf(`^[\W_]*(?:[^\W_]+[\W_]+){%d}`, words), false)
	if re == nil {
		return torrentTitle
	}
	out, err := re.Replace(torrentTitle, "", -1, 1)
	if err != nil {
		return torrentTitle
	}
	return out
}

func countMatches(re *regexp2.Regexp, s string) int {
	n := 0
	m, _ := re.FindStringMatch(s)
	for m != nil {
		n++
		m, _ = re.FindNextMatch(m)
	}
	return n
}

// AudioLanguageParser re-parses a release name with its subtitle tags
// removed (rank_results._audio_languages calls PTT for that).
type AudioLanguageParser func(title string) []string

func audioLanguages(r *Release, detected []string, reparse AudioLanguageParser) []string {
	if r.AudioLanguages != nil {
		return r.AudioLanguages
	}
	if r.Parsed.Dubbed || !reSearch(subtitleTagRe, r.Title) {
		return detected
	}
	if reparse == nil {
		return detected
	}
	stripped, _ := subtitleTagRe.Replace(r.Title, ".", -1, -1)
	var out []string
	for _, l := range reparse(stripped) {
		out = append(out, strings.ToLower(l))
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

var maxResRank = map[string]int{"2160p": 4, "4k": 4, "1080p": 3, "1080i": 3, "720p": 2, "576p": 1, "480p": 1, "sd": 1}

// Score computes rank_result_key's total for a movie and stores the
// breakdown in r.Score.
func Score(r *Release, q Query, v Version, reparse AudioLanguageParser) {
	p := r.Parsed
	extracted := p.Title
	if extracted == "" {
		extracted = r.Title
	}

	resolutionWeight := v.Float("resolution_weight", 3)
	hdrWeight := v.Float("hdr_weight", 3)
	similarityWeight := v.Float("similarity_weight", 3)
	sizeWeight := v.Float("size_weight", 3)
	bitrateWeight := v.Float("bitrate_weight", 3)
	countryWeight := v.Float("country_weight", 3)
	languageWeight := v.Float("language_weight", 3)
	yearWeight := v.Float("year_match_weight", 3)
	foreignPenaltySetting := math.Abs(v.Float("foreign_language_penalty", 30))
	adPenaltySetting := v.Float("audio_description_penalty", 10000)

	nq := strings.ToLower(NormalizeTitle(q.Title))
	simExtracted := float64(Ratio(strings.ToLower(NormalizeTitle(extracted)), nq)) / 100
	simFilename := 0.0
	if r.Filename != "" {
		if nf := strings.ToLower(NormalizeTitle(r.Filename)); nf != "" {
			simFilename = float64(Ratio(nf, nq)) / 100
		}
	}
	titleSimilarity := math.Max(simExtracted, simFilename)

	resolutionScore := p.ResolutionRank
	if resolutionScore == 0 && strings.ToLower(p.Resolution) == "unknown" {
		resolutionScore = 1
	}
	if mr, ok := maxResRank[strings.ToLower(v.String("max_resolution", ""))]; ok && resolutionScore > mr {
		resolutionScore = mr
	}
	hdrScore := 0.0
	if p.IsHDR && v.Bool("enable_hdr", true) {
		hdrScore = 1
	}

	countryScore := 0.0
	if mc := strings.ToLower(r.MediaCountry); mc != "" {
		rc := strings.ToLower(p.Country)
		switch {
		case mc == "us" && (rc == "" || rc == "us"):
			countryScore = 10
		case mc == "us":
			countryScore = -5
		case rc != "" && rc == mc:
			countryScore = 10
		case rc != "":
			countryScore = -5
		}
	}

	yearMatch := 0.0
	if q.Year != 0 {
		switch {
		case len(p.Years) > 1:
			switch {
			case containsInt(p.Years, q.Year):
				yearMatch = 5
			case anyNear(p.Years, q.Year):
				yearMatch = 2.5
			default:
				yearMatch = -5
			}
		case len(p.Years) == 1:
			y := p.Years[0]
			switch {
			case y == q.Year:
				yearMatch = 5
			case abs(q.Year-y) <= 1:
				yearMatch = 2.5
			default:
				yearMatch = -5
			}
		}
	}

	indexerBonus := 0.0
	if inst := strings.ToLower(r.ScraperInstance); strings.Contains(inst, "apachetorrent") || strings.Contains(inst, "redetorrent") {
		indexerBonus = 10000
	}

	normalizedSimilarity := titleSimilarity * 10
	normalizedResolution := float64(resolutionScore) * 50
	normalizedHDR := hdrScore * 10

	normalizedSize := sizeScore(r.SizeGB, v)
	normalizedBitrate := bitrateScore(r.BitrateK, p.Resolution, v)

	languageScore := 0.0
	if q.TranslatedTitle != "" {
		sim := float64(Ratio(strings.ToLower(NormalizeTitle(p.Title)), strings.ToLower(NormalizeTitle(q.TranslatedTitle)))) / 100
		if sim >= 0.90 {
			languageScore = 100
		} else {
			languageScore = -25
		}
	}
	if !r.HasLanguageCodes {
		languageScore += 50
	} else if len(r.DetectedLanguageCodes) > 0 {
		languageScore += 25
	}

	var detected []string
	for _, l := range p.Languages {
		detected = append(detected, strings.ToLower(l))
	}
	foreignPenalty, extraAudio := 0.0, 0.0
	if q.PreferredLanguage != "" {
		pref := strings.ToLower(q.PreferredLanguage)
		var audio []string
		if len(detected) > 0 {
			audio = audioLanguages(r, detected, reparse)
		}
		tags := releaseTags(r.Title, extracted)
		if contains(audio, pref) && pref != "en" {
			languageScore += 75
		}
		if len(audio) > 0 && !contains(audio, pref) {
			isMulti := contains(audio, "multi") || reSearch(multiAudioRe, tags)
			isOriginal := q.OriginalLanguage != "" && contains(audio, strings.ToLower(q.OriginalLanguage))
			if !isMulti && !isOriginal {
				foreignPenalty = -foreignPenaltySetting * languageWeight
			}
		}
		if q.OriginalLanguage != "" && strings.ToLower(q.OriginalLanguage) != pref {
			orig := strings.ToLower(q.OriginalLanguage)
			otherDubs := false
			for _, l := range audio {
				if l != pref && l != orig && l != "multi" {
					otherDubs = true
				}
			}
			full := math.Min(extraAudioBonusCap, foreignPenaltySetting*languageWeight)
			switch {
			case contains(audio, pref) || (reSearch(dualAudioRe, tags) && !otherDubs):
				extraAudio = full
			case reSearch(multiAudioRe, tags) && !otherDubs:
				extraAudio = full / 2
			}
		}
	}

	adPenalty := 0.0
	if adPenaltySetting != 0 && (reSearch(audioDescriptionRe, releaseTags(r.Title, extracted)) ||
		(reSearch(audioDescriptionRe, extracted) && !reSearch(audioDescriptionRe, q.Title))) {
		adPenalty = -adPenaltySetting
	}

	weightedSimilarity := normalizedSimilarity * similarityWeight
	weightedResolution := normalizedResolution * resolutionWeight
	weightedHDR := normalizedHDR * hdrWeight
	weightedSize := normalizedSize * sizeWeight
	weightedBitrate := normalizedBitrate * bitrateWeight
	weightedCountry := countryScore * countryWeight
	weightedLanguage := languageScore * languageWeight
	weightedYear := yearMatch * yearWeight

	fields := []string{strings.ToLower(r.Title), strings.ToLower(r.Filename), strings.ToLower(r.BingeGroup)}
	preferred := 0.0
	preferred += checkPreferred(v.WeightedPatterns("preferred_filter_in"), fields, true)
	preferred += checkPreferred(v.WeightedPatterns("preferred_filter_out"), fields, false)

	versionScraperPriority := 0.0
	if v.Bool("enable_scraper_priorities", false) {
		instance := strings.SplitN(r.Source, " - ", 2)[0]
		if instance != "" {
			if sp, ok := v["scraper_priorities"].(map[string]any); ok && len(sp) > 0 {
				versionScraperPriority = Version(sp).Float(instance, 0)
			} else {
				versionScraperPriority = math.Trunc(v.Float(instance, 0))
			}
		}
	}

	// Season/episode, pack scores and num_items are 0 for movies. For a
	// single-episode request a pack takes SINGLE_EPISODE_PENALTY; the flat
	// pack bonus only applies to multi (pack) searches, never made here.
	var seasonScore, episodeScore, packScore float64
	if q.isEpisode() {
		if s := r.Parsed.Season; s != nil && *s == q.Season {
			seasonScore = 25
		}
		if e := r.Parsed.Episode; e != nil && *e == q.Episode {
			episodeScore = 25
		}
		if r.FileMatch {
			seasonScore, episodeScore = 25, 25
		}
		if r.Pack {
			packScore = -500
		}
	}
	total := weightedSimilarity +
		weightedResolution +
		weightedHDR +
		weightedSize +
		weightedBitrate +
		weightedCountry +
		weightedLanguage +
		weightedYear +
		seasonScore + episodeScore + packScore + 0 +
		preferred +
		r.LanguageCodePenalty +
		foreignPenalty +
		extraAudio +
		adPenalty +
		indexerBonus +
		r.ScraperPriority +
		versionScraperPriority

	contentType := 0.0
	switch {
	case r.IsAnime:
	case !q.isEpisode() && reSearch(movieEpisodeRe, r.Title):
		contentType = -500
	case q.isEpisode() && !reSearch(movieEpisodeRe, r.Title) && !r.Parsed.Complete:
		// No TV markers: only a multi-year range ("[2008-2013]") looks like a show.
		contentType = -500
		if m := yearRangeRe.FindStringSubmatch(r.Title); m != nil {
			a, _ := strconv.Atoi(m[1])
			b, _ := strconv.Atoi(m[2])
			if b-a > 1 {
				contentType = 0
			}
		}
	}
	total += contentType

	r.Score = Breakdown{
		Similarity: weightedSimilarity, Resolution: weightedResolution, HDR: weightedHDR,
		Size: weightedSize, Bitrate: weightedBitrate, Country: weightedCountry,
		Language: weightedLanguage, YearMatch: weightedYear, PreferredFilter: preferred,
		SeasonMatch: seasonScore, EpisodeMatch: episodeScore, Pack: packScore,
		ContentType: contentType, LanguageCodePenalty: r.LanguageCodePenalty,
		ForeignLanguagePenalty: foreignPenalty, ExtraAudioBonus: extraAudio,
		AudioDescriptionPenalty: adPenalty, ScraperPriority: r.ScraperPriority,
		VersionScraperPriority: versionScraperPriority, Total: total, yearMatch: yearMatch,
	}
	if !v.Bool("enable_hdr", true) {
		r.Score.HDR = 0
	}
}

func sizeScore(current float64, v Version) float64 {
	minS := v.Float("min_size_gb", 0.01)
	maxS := v.FloatOrInf("max_size_gb")
	if current < minS {
		return 0
	}
	factor := 0.0
	if !math.IsInf(maxS, 1) && maxS > minS {
		factor = (current - minS) / (maxS - minS)
	} else {
		ref := 30.0 // movie reference cap
		if ref <= minS {
			if minS > 0 {
				ref = minS * 2
			} else {
				ref = 1
			}
		}
		if ref > minS {
			factor = (current - minS) / (ref - minS)
		}
	}
	factor = math.Max(0, math.Min(factor, 1))
	return math.Pow(factor, 1.5) * 20
}

func bitrateScore(kbps float64, resolution string, v Version) float64 {
	minB := v.Float("min_bitrate_mbps", 0)
	maxB := v.FloatOrInf("max_bitrate_mbps")
	mbps := kbps / 1000
	if mbps < minB {
		return 0
	}
	factor := 0.0
	if !math.IsInf(maxB, 1) && maxB > minB {
		factor = (mbps - minB) / (maxB - minB)
	} else {
		res := strings.ToLower(resolution)
		if res == "" {
			res = "unknown"
		}
		ref := 3.0
		switch {
		case strings.Contains(res, "2160p") || strings.Contains(res, "4k"):
			ref = 25
		case strings.Contains(res, "1080p"):
			ref = 12
		case strings.Contains(res, "720p"):
			ref = 6
		}
		if ref <= minB {
			if minB > 0 {
				ref = minB * 2
			} else {
				ref = 1
			}
		}
		if ref > minB {
			factor = (mbps - minB) / (ref - minB)
		}
	}
	factor = math.Max(0, math.Min(factor, 1))
	return math.Pow(factor, 1.5) * 20
}

func containsInt(xs []int, x int) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func anyNear(xs []int, x int) bool {
	for _, y := range xs {
		if abs(x-y) <= 1 {
			return true
		}
	}
	return false
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// Less orders releases as cli_debrid's sort key does:
// (-total, -year_match, -season, -episode, original_title).
func Less(a, b *Release) bool {
	if a.Score.Total != b.Score.Total {
		return a.Score.Total > b.Score.Total
	}
	if a.Score.yearMatch != b.Score.yearMatch {
		return a.Score.yearMatch > b.Score.yearMatch
	}
	return a.Title < b.Title
}
