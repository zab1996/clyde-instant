// Package lang knows languages under the codes and names that Plex, ffprobe
// and the subtitle providers use.
package lang

import (
	"sort"
	"strings"
)

// Language is one language under the names the providers and Plex use.
type Language struct {
	Code1 string // ISO 639-1: settings, OpenSubtitles, SubDL
	Code2 string // ISO 639-2/B: Plex languageCode, Gestdown, ffprobe tags
	Name  string // English name: display, SubSource (lower case)
}

var langs = []Language{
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

// terminology maps the other ISO 639-2 spellings (terminology codes) of a
// language to the one in Code2, as ffprobe and some providers write them.
var terminology = map[string]string{"fra": "fre", "deu": "ger", "nld": "dut", "ces": "cze", "slk": "slo", "ron": "rum",
	"ell": "gre", "fas": "per", "zho": "chi", "msa": "may", "isl": "ice", "eus": "baq", "mkd": "mac", "sqi": "alb",
	"nob": "nor", "nno": "nor"}

// Find looks a language up by any of its codes or its name.
func Find(s string) (Language, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if a, ok := terminology[s]; ok {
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
	return Language{}, false
}

// Same reports whether two language codes or names mean one language.
func Same(a, b string) bool {
	la, ok1 := Find(a)
	lb, ok2 := Find(b)
	return ok1 && ok2 && la.Code1 == lb.Code1
}

// All lists every language by name.
func All() []Language {
	out := append([]Language(nil), langs...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Terminology is the ISO 639-2/T code (fra, deu), which some services take
// instead of the bibliographic one in Code2.
func (l Language) Terminology() string {
	for t, b := range terminology {
		if b == l.Code2 && t != "nob" && t != "nno" { // Norwegian's two written forms
			return t
		}
	}
	return l.Code2
}
