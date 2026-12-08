package subtitles

import (
	"sort"
	"strings"
)

// Lang is one language under the names the providers and Plex use.
type Lang struct {
	Code1 string // ISO 639-1: settings, OpenSubtitles, SubDL
	Code2 string // ISO 639-2/B: Plex languageCode, Gestdown, ffprobe tags
	Name  string // English name: display, SubSource (lower case)
}

var langs = []Lang{
	{"en", "eng", "English"}, {"fr", "fre", "French"}, {"de", "ger", "German"}, {"es", "spa", "Spanish"},
	{"it", "ita", "Italian"}, {"pt", "por", "Portuguese"}, {"nl", "dut", "Dutch"}, {"sv", "swe", "Swedish"},
	{"da", "dan", "Danish"}, {"no", "nor", "Norwegian"}, {"fi", "fin", "Finnish"}, {"is", "ice", "Icelandic"},
	{"pl", "pol", "Polish"}, {"cs", "cze", "Czech"}, {"sk", "slo", "Slovak"}, {"sl", "slv", "Slovenian"},
	{"hr", "hrv", "Croatian"}, {"sr", "srp", "Serbian"}, {"bs", "bos", "Bosnian"}, {"hu", "hun", "Hungarian"},
	{"ro", "rum", "Romanian"}, {"bg", "bul", "Bulgarian"}, {"el", "gre", "Greek"}, {"tr", "tur", "Turkish"},
	{"ru", "rus", "Russian"}, {"uk", "ukr", "Ukrainian"}, {"et", "est", "Estonian"}, {"lv", "lav", "Latvian"},
	{"lt", "lit", "Lithuanian"}, {"he", "heb", "Hebrew"}, {"ar", "ara", "Arabic"}, {"fa", "per", "Persian"},
	{"hi", "hin", "Hindi"}, {"bn", "ben", "Bengali"}, {"ta", "tam", "Tamil"}, {"te", "tel", "Telugu"},
	{"ml", "mal", "Malayalam"}, {"ur", "urd", "Urdu"}, {"th", "tha", "Thai"}, {"vi", "vie", "Vietnamese"},
	{"id", "ind", "Indonesian"}, {"ms", "may", "Malay"}, {"zh", "chi", "Chinese"}, {"ja", "jpn", "Japanese"},
	{"ko", "kor", "Korean"}, {"ca", "cat", "Catalan"}, {"eu", "baq", "Basque"}, {"gl", "glg", "Galician"},
	{"mk", "mac", "Macedonian"}, {"sq", "alb", "Albanian"}, {"tl", "tgl", "Tagalog"},
}

// alt2 are other ISO 639-2 spellings (terminology codes) for the same
// language, as ffprobe and some providers write them.
var alt2 = map[string]string{"fra": "fre", "deu": "ger", "nld": "dut", "ces": "cze", "slk": "slo", "ron": "rum",
	"ell": "gre", "fas": "per", "zho": "chi", "msa": "may", "isl": "ice", "eus": "baq", "mkd": "mac", "sqi": "alb",
	"nob": "nor", "nno": "nor"}

// Find looks a language up by any of its codes or its name.
func Find(s string) (Lang, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if a, ok := alt2[s]; ok {
		s = a
	}
	if len(s) > 2 && strings.Contains(s, "-") { // pt-br, zh-cn
		s, _, _ = strings.Cut(s, "-")
	}
	for _, l := range langs {
		if s == l.Code1 || s == l.Code2 || s == strings.ToLower(l.Name) {
			return l, true
		}
	}
	return Lang{}, false
}

// Same reports whether two language codes or names mean one language.
func Same(a, b string) bool {
	la, ok1 := Find(a)
	lb, ok2 := Find(b)
	return ok1 && ok2 && la.Code1 == lb.Code1
}

// Languages lists every language subtitles can be fetched in, by name.
func Languages() []Lang {
	out := append([]Lang(nil), langs...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
