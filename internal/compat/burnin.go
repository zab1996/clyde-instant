package compat

import (
	"fmt"
	"strings"

	"github.com/dlclark/regexp2"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/lang"
)

// Burned-in subtitles: a release named for another language's subtitles
// ("NL Subs", "Swesub", "KORSUB") or as hardcoded ("HC", "Hardsub") whose
// file holds no such subtitle track has them in the picture, where no
// player can turn them off.

var (
	langSubsRe = regexp2.MustCompile(`(?i)(?<![a-z])([a-z]{2,7})[ ._-]?subs?(?![a-z])`, regexp2.None)
	hardSubRe  = regexp2.MustCompile(`(?i)(?<![a-z])(?:hc|hardsub(?:bed|s)?|hardcoded(?:[ ._-]?subs?)?)(?![a-z])`, regexp2.None)
	// groups of languages that release names use
	subGroups = map[string]string{"nordic": "nordic", "scandi": "nordic", "nlsub": "dut", "nl": "dut"}
)

// SubsInName is the subtitle language a release name announces ("" when it
// says hardcoded without a language); ok is false when it announces none.
func SubsInName(title string) (code string, ok bool) {
	if m, _ := hardSubRe.FindStringMatch(title); m != nil {
		return "", true
	}
	for m, _ := langSubsRe.FindStringMatch(title); m != nil; m, _ = langSubsRe.FindNextMatch(m) {
		word := strings.ToLower(m.GroupByNumber(1).String())
		if word == "no" { // "No Subs", not Norwegian
			continue
		}
		if g, ok := subGroups[word]; ok {
			return g, true
		}
		if l, ok := lang.Find(word); ok && len(word) >= 2 {
			return l.Code2, true
		}
	}
	return "", false
}

// BurnedSubs says why a release is not wanted for a viewer of language
// want (a code or name): its name announces other subtitles that its file
// does not hold as a track. "" when it is fine.
func BurnedSubs(title string, info *catalog.MediaInfo, want string) string {
	code, ok := SubsInName(title)
	if !ok || info == nil || info.Placeholder {
		return ""
	}
	if code != "" && want != "" && lang.Same(code, want) {
		return "" // subtitles in the viewer's language
	}
	for _, s := range info.Streams {
		if s.Type == 3 && (code == "" || lang.Same(s.Language, code) || (code == "nordic" && s.Language != "")) {
			return "" // a track: the player can turn it off
		}
	}
	name := "foreign"
	if l, ok := lang.Find(code); ok {
		name = l.Name
	} else if code == "nordic" {
		name = "Nordic"
	}
	return fmt.Sprintf("%s subtitles burned into the picture", name)
}
