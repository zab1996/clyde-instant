package webui

// The Version fields Clyde Instant uses, in cli_debrid's names and defaults
// (utilities/settings_schema.py), with labels for the editor.

type fieldKind int

const (
	kindText fieldKind = iota
	kindSelect
	kindBool
	kindNumber
	kindPatterns         // filter_in / filter_out: one pattern per line
	kindWeightedPatterns // preferred_filter_in/out: "pattern | weight" per line
)

type field struct {
	Key, Label, Help string
	Kind             fieldKind
	Options          []string
	Group            string
}

var versionFields = []field{
	{Key: "max_resolution", Label: "Resolution", Kind: kindSelect, Options: []string{"2160p", "1080p", "720p", "SD"}, Group: "Quality",
		Help: "Compared with the rule below."},
	{Key: "resolution_wanted", Label: "Resolution rule", Kind: kindSelect, Options: []string{"<=", "==", ">="}, Group: "Quality",
		Help: "<= at most, == exactly, >= at least."},
	{Key: "enable_hdr", Label: "Allow HDR", Kind: kindBool, Group: "Quality"},
	{Key: "language_code", Label: "Language", Kind: kindText, Group: "Quality",
		Help: "Preferred audio language (ISO 639-1, e.g. en). Releases with only other dubs are penalised."},
	{Key: "min_size_gb", Label: "Min size (GB)", Kind: kindNumber, Group: "Limits"},
	{Key: "max_size_gb", Label: "Max size (GB)", Kind: kindNumber, Group: "Limits", Help: "Empty: no limit."},
	{Key: "min_bitrate_mbps", Label: "Min bitrate (Mbps)", Kind: kindNumber, Group: "Limits"},
	{Key: "max_bitrate_mbps", Label: "Max bitrate (Mbps)", Kind: kindNumber, Group: "Limits", Help: "Empty: no limit."},
	{Key: "similarity_threshold", Label: "Title similarity threshold", Kind: kindNumber, Group: "Matching",
		Help: "0-1. Short titles use a stricter threshold automatically."},
	{Key: "similarity_threshold_anime", Label: "Anime similarity threshold", Kind: kindNumber, Group: "Matching"},
	{Key: "resolution_weight", Label: "Resolution weight", Kind: kindNumber, Group: "Weights"},
	{Key: "hdr_weight", Label: "HDR weight", Kind: kindNumber, Group: "Weights"},
	{Key: "similarity_weight", Label: "Similarity weight", Kind: kindNumber, Group: "Weights"},
	{Key: "size_weight", Label: "Size weight", Kind: kindNumber, Group: "Weights"},
	{Key: "bitrate_weight", Label: "Bitrate weight", Kind: kindNumber, Group: "Weights"},
	{Key: "year_match_weight", Label: "Year match weight", Kind: kindNumber, Group: "Weights"},
	{Key: "foreign_language_penalty", Label: "Foreign language penalty", Kind: kindNumber, Group: "Weights"},
	{Key: "audio_description_penalty", Label: "Audio description penalty", Kind: kindNumber, Group: "Weights",
		Help: "Negative values prefer audio-description releases."},
	{Key: "filter_in", Label: "Filter in", Kind: kindPatterns, Group: "Filters",
		Help: "One per line. A release must match one. Regex, or \"quoted\" for a literal. End a line with @realdebrid, @torbox, @debrid or @nzb to limit where it applies."},
	{Key: "filter_out", Label: "Filter out", Kind: kindPatterns, Group: "Filters",
		Help: "One per line. Releases matching any are dropped. End a line with @realdebrid or @torbox to apply it to that account only (the release can still play from the other)."},
	{Key: "preferred_filter_in", Label: "Preferred (bonus)", Kind: kindWeightedPatterns, Group: "Filters",
		Help: "pattern | weight, one per line."},
	{Key: "preferred_filter_out", Label: "Preferred against (penalty)", Kind: kindWeightedPatterns, Group: "Filters",
		Help: "pattern | weight, one per line."},
}
