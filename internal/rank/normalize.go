package rank

import (
	"html"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Port of cli_debrid scraper/functions/similarity_checks.py:normalize_title.

var (
	bare039s     = regexp.MustCompile(`\b039\s+s\b`)
	bare039      = regexp.MustCompile(`\s+039\s+`)
	shieldRe     = regexp.MustCompile(`(?i)S\.H\.I\.E\.L\.D\.?|S\s+H\s+I\s+E\s+L\s+D`)
	swatRe       = regexp.MustCompile(`(?i)S\.W\.A\.T\.?|S\s+W\s+A\s+T`)
	punctRe      = regexp.MustCompile(`[':()\[\]{}]`)
	spaceRe      = regexp.MustCompile(`[\s_]+`)
	multiPeriod  = regexp.MustCompile(`\.+`)
	superSubRepl = strings.NewReplacer(
		"⁰", "0", "¹", "1", "²", "2", "³", "3", "⁴", "4", "⁵", "5", "⁶", "6", "⁷", "7", "⁸", "8", "⁹", "9",
		"₀", "0", "₁", "1", "₂", "2", "₃", "3", "₄", "4", "₅", "5", "₆", "6", "₇", "7", "₈", "8", "₉", "9")
)

// pyWord is Python re's \w for str patterns: str.isalnum() or '_'.
func pyWord(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
}

// pyDigit is Python re's \d for str patterns: Unicode decimal digits.
func pyDigit(r rune) bool { return unicode.Is(unicode.Nd, r) }

func asciiLetter(r rune) bool { return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') }

// NormalizeTitle lowercases a title into dot-separated ASCII words.
func NormalizeTitle(title string) string {
	title = html.UnescapeString(title)
	title = bare039s.ReplaceAllString(title, "'s")
	title = bare039.ReplaceAllString(title, "'")
	if strings.Contains(title, "&") {
		title = strings.NewReplacer("&039;", "'", "&039s", "'s", "&#39;", "'").Replace(title)
	}
	title = superSubRepl.Replace(title)
	if strings.Contains(title, "%") {
		title = strings.ReplaceAll(title, "1%", "1.percent")
		title = strings.ReplaceAll(title, "1.%", "1.percent")
	}
	title = strings.ReplaceAll(title, "/", " ")

	s := norm.NFKD.String(title)
	s = shieldRe.ReplaceAllString(s, "SHIELD")
	s = swatRe.ReplaceAllString(s, "SWAT")
	s = punctRe.ReplaceAllString(s, "")
	s = spaceRe.ReplaceAllString(s, ".")
	s = multiPeriod.ReplaceAllString(s, ".")

	// re.sub(r'(?<=[^.\w])(\w)(?=[^.\w])', r'.\1.'): a lone word character
	// between two characters that are neither '.' nor word characters.
	rs := []rune(s)
	var b []rune
	for i, r := range rs {
		if pyWord(r) && i > 0 && i < len(rs)-1 && isSep(rs[i-1]) && isSep(rs[i+1]) {
			b = append(b, '.', r, '.')
			continue
		}
		b = append(b, r)
	}
	s = multiPeriod.ReplaceAllString(string(b), ".")

	// Period at digit/letter boundaries: 'accountant2' -> 'accountant.2'.
	rs = []rune(s)
	b = b[:0]
	for i, r := range rs {
		if i > 0 {
			p := rs[i-1]
			if (pyDigit(p) && asciiLetter(r)) || (asciiLetter(p) && pyDigit(r)) {
				b = append(b, '.')
			}
		}
		b = append(b, r)
	}
	s = multiPeriod.ReplaceAllString(string(b), ".")

	// Keep ASCII alphanumerics and '.', '-', '&'.
	var out strings.Builder
	for _, r := range s {
		if r < 128 && (r == '.' || r == '-' || r == '&' || unicode.IsLetter(r) || unicode.IsDigit(r)) {
			out.WriteRune(r)
		}
	}
	return strings.ToLower(strings.Trim(out.String(), "."))
}

func isSep(r rune) bool { return r != '.' && !pyWord(r) }
