package subtitles

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
)

// maxFile bounds a downloaded subtitle or archive.
const maxFile = 8 << 20

var errNoSubtitle = errors.New("no subtitle file in the download")

// normalize turns a provider's download into UTF-8 SRT: it unpacks a zip
// (picking the entry that best matches the episode), converts WebVTT, and
// re-encodes legacy code pages. lang picks the likely code page.
func normalize(data []byte, lang string, season, episode int) ([]byte, error) {
	if bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		var err error
		if data, err = fromZip(data, season, episode); err != nil {
			return nil, err
		}
	}
	text := toUTF8(data, lang)
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if strings.HasPrefix(strings.TrimSpace(text), "WEBVTT") {
		text = vttToSRT(text)
	}
	if !looksLikeSRT(text) {
		return nil, errors.New("download is not an SRT or WebVTT subtitle")
	}
	return []byte(strings.TrimSpace(text) + "\n"), nil
}

var srtTiming = regexp.MustCompile(`\d{1,2}:\d{2}:\d{2}[,.]\d{1,3}\s*-->\s*\d{1,2}:\d{2}:\d{2}[,.]\d{1,3}`)

func looksLikeSRT(s string) bool { return len(srtTiming.FindAllStringIndex(s, 3)) >= 3 }

func fromZip(data []byte, season, episode int) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	var best *zip.File
	bestScore := -1
	for _, f := range zr.File {
		ext := strings.ToLower(path.Ext(f.Name))
		if f.FileInfo().IsDir() || (ext != ".srt" && ext != ".vtt") || f.UncompressedSize64 > maxFile {
			continue
		}
		score := 1
		if ext == ".srt" {
			score++
		}
		if season > 0 && episode > 0 && matchesEpisode(f.Name, season, episode) {
			score += 10
		}
		if score > bestScore {
			best, bestScore = f, score
		}
	}
	if best == nil {
		return nil, errNoSubtitle
	}
	rc, err := best.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, maxFile))
}

var sxxexx = regexp.MustCompile(`(?i)s(\d{1,2})[ ._-]?e(\d{1,3})|(\d{1,2})x(\d{2,3})`)

func matchesEpisode(name string, season, episode int) bool {
	for _, m := range sxxexx.FindAllStringSubmatch(name, -1) {
		s, e := m[1], m[2]
		if s == "" {
			s, e = m[3], m[4]
		}
		if atoi(s) == season && atoi(e) == episode {
			return true
		}
	}
	return false
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// codePages are the usual legacy encodings of subtitles by language.
var codePages = map[string]encoding.Encoding{
	"pl": charmap.Windows1250, "cs": charmap.Windows1250, "sk": charmap.Windows1250, "sl": charmap.Windows1250,
	"hr": charmap.Windows1250, "hu": charmap.Windows1250, "ro": charmap.Windows1250, "bs": charmap.Windows1250,
	"sq": charmap.Windows1250,
	"ru": charmap.Windows1251, "uk": charmap.Windows1251, "bg": charmap.Windows1251, "mk": charmap.Windows1251,
	"sr": charmap.Windows1251,
	"el": charmap.Windows1253, "tr": charmap.Windows1254, "he": charmap.Windows1255, "ar": charmap.Windows1256,
	"fa": charmap.Windows1256, "et": charmap.Windows1257, "lv": charmap.Windows1257, "lt": charmap.Windows1257,
	"vi": charmap.Windows1258, "th": charmap.Windows874,
}

func toUTF8(data []byte, lang string) string {
	switch {
	case bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}):
		return string(data[3:])
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}), bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		if out, err := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewDecoder().Bytes(data); err == nil {
			return string(out)
		}
	case utf8.Valid(data):
		return string(data)
	}
	enc := encoding.Encoding(charmap.Windows1252)
	if l, ok := Find(lang); ok {
		if cp := codePages[l.Code1]; cp != nil {
			enc = cp
		}
	}
	if out, err := enc.NewDecoder().Bytes(data); err == nil {
		return string(out)
	}
	return strings.ToValidUTF8(string(data), "?")
}

var vttTime = regexp.MustCompile(`(?m)^((?:\d{2}:)?\d{2}:\d{2})\.(\d{3})\s*-->\s*((?:\d{2}:)?\d{2}:\d{2})\.(\d{3})[^\n]*$`)

// vttToSRT numbers the cues and writes SRT timings; cue settings and
// header blocks are dropped.
func vttToSRT(s string) string {
	var out strings.Builder
	n := 0
	for _, block := range strings.Split(s, "\n\n") {
		lines := strings.Split(strings.TrimSpace(block), "\n")
		for i, l := range lines {
			m := vttTime.FindStringSubmatch(l)
			if m == nil {
				continue
			}
			n++
			out.WriteString(itoa(n) + "\n" + srtClock(m[1]) + "," + m[2] + " --> " + srtClock(m[3]) + "," + m[4] + "\n")
			out.WriteString(strings.Join(lines[i+1:], "\n") + "\n\n")
			break
		}
	}
	return out.String()
}

func srtClock(t string) string {
	if strings.Count(t, ":") == 1 {
		return "00:" + t
	}
	return t
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
