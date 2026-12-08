package webui

// The Version fields Clyde Instant uses, in cli_debrid's names and defaults
// (utilities/settings_schema.py), with labels for the editor.

type fieldKind int

const (
	kindText fieldKind = iota
	kindSelect
	kindBool
	kindNumber
	kindPatterns         // filter_in / filter_out: pattern and where it applies, per row
	kindWeightedPatterns // preferred_filter_in/out: pattern and weight, per row
)

type field struct {
	Key, Label, Help string
	Kind             fieldKind
	Options          []string
	Group            string
	Default          string // what an empty field means (the ranking's default)
}

// groupHelp explains each section of the Version editor.
var groupHelp = map[string]string{
	"Quality":  "Which resolutions qualify, and the audio language you want.",
	"Limits":   "Releases outside these are dropped. Sizes are per movie or per episode.",
	"Matching": "How closely a release name must match the title (0 to 1).",
	"Weights":  "How much each quality counts when releases are scored. Higher counts more.",
	"Filters":  "Words or regular expressions that drop, require or prefer releases.",
	"Fallback": "What to play when this Version has nothing, as in Clyde.",
}

var versionFields = []field{
	{Key: "max_resolution", Label: "Resolution", Kind: kindSelect, Options: []string{"2160p", "1080p", "720p", "SD"}, Group: "Quality",
		Help: "Compared with the rule below."},
	{Key: "resolution_wanted", Label: "Resolution rule", Kind: kindSelect, Options: []string{"<=", "==", ">="}, Group: "Quality",
		Help: "<= at most, == exactly, >= at least."},
	{Key: "enable_hdr", Label: "Allow HDR", Kind: kindBool, Group: "Quality"},
	{Key: "language_code", Label: "Language", Kind: kindText, Group: "Quality",
		Help: "Preferred audio language (ISO 639-1, e.g. en). Releases with only other dubs are penalised."},
	{Key: "min_size_gb", Label: "Min size (GB)", Kind: kindNumber, Group: "Limits", Default: "0.01"},
	{Key: "max_size_gb", Label: "Max size (GB)", Kind: kindNumber, Group: "Limits", Default: "no limit", Help: "Empty: no limit."},
	{Key: "min_bitrate_mbps", Label: "Min bitrate (Mbps)", Kind: kindNumber, Group: "Limits", Default: "0"},
	{Key: "max_bitrate_mbps", Label: "Max bitrate (Mbps)", Kind: kindNumber, Group: "Limits", Default: "no limit", Help: "Empty: no limit."},
	{Key: "similarity_threshold", Label: "Title similarity threshold", Kind: kindNumber, Group: "Matching", Default: "0.8",
		Help: "0-1. Short titles use a stricter threshold automatically."},
	{Key: "similarity_threshold_anime", Label: "Anime similarity threshold", Kind: kindNumber, Group: "Matching", Default: "0.6"},
	{Key: "resolution_weight", Label: "Resolution weight", Kind: kindNumber, Group: "Weights", Default: "3"},
	{Key: "hdr_weight", Label: "HDR weight", Kind: kindNumber, Group: "Weights", Default: "3"},
	{Key: "similarity_weight", Label: "Similarity weight", Kind: kindNumber, Group: "Weights", Default: "3"},
	{Key: "size_weight", Label: "Size weight", Kind: kindNumber, Group: "Weights", Default: "3"},
	{Key: "bitrate_weight", Label: "Bitrate weight", Kind: kindNumber, Group: "Weights", Default: "3"},
	{Key: "year_match_weight", Label: "Year match weight", Kind: kindNumber, Group: "Weights", Default: "3"},
	{Key: "foreign_language_penalty", Label: "Foreign language penalty", Kind: kindNumber, Group: "Weights", Default: "30"},
	{Key: "audio_description_penalty", Label: "Audio description penalty", Kind: kindNumber, Group: "Weights", Default: "10000",
		Help: "Negative values prefer audio-description releases."},
	{Key: "fallback_version", Label: "Fallback Version", Kind: kindSelect, Group: "Fallback",
		Help: "When this Version finds nothing playable (nothing passes its filters, or none of its releases works), the title plays with this one instead. Fallbacks can chain."},
	{Key: "filter_in", Label: "Filter in", Kind: kindPatterns, Group: "Filters",
		Help: "A release must match one of these. A regular expression, or \"quoted\" for exact text. Applies to: a filter limited to one place counts only for releases from there."},
	{Key: "filter_out", Label: "Filter out", Kind: kindPatterns, Group: "Filters",
		Help: "Releases matching any of these are dropped. Limited to one account or to Usenet, the release is only dropped there: it can still play from the others."},
	{Key: "preferred_filter_in", Label: "Preferred (bonus)", Kind: kindWeightedPatterns, Group: "Filters",
		Help: "Releases matching one get its weight added to their score."},
	{Key: "preferred_filter_out", Label: "Preferred against (penalty)", Kind: kindWeightedPatterns, Group: "Filters",
		Help: "Releases matching one get its weight taken off their score."},
}
