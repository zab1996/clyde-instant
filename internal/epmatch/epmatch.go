// Package epmatch judges the files inside a release by name: whether one is
// a video, and whether it is a given TV episode (to pick it from a pack).
package epmatch

import (
	"path"
	"regexp"
	"strconv"
	"strings"
)

var (
	// S02E03, S02E03E04E05, S02E03-E05, S02E03-05, s2.e3
	sxe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s(\d{1,2})[ ._-]?e(\d{1,4})((?:[ ._-]?e\d{1,4}|-\d{1,3}(?:[\s._\-\])]|$))*)`)
	num = regexp.MustCompile(`\d+`)
	// 2x03
	nx = regexp.MustCompile(`(?i)(?:^|[^0-9])(\d{1,2})x(\d{2,3})(?:[^0-9]|$)`)
)

var videoExt = map[string]bool{".mkv": true, ".mp4": true, ".m4v": true, ".avi": true, ".mov": true, ".ts": true,
	".m2ts": true, ".wmv": true, ".webm": true, ".mpg": true}

// IsVideo reports whether name ends like a video file.
func IsVideo(name string) bool { return videoExt[strings.ToLower(path.Ext(name))] }

// absNum finds standalone episode numbers: "- 001", "_001_", " 01 ",
// "(001)", "E001", "Ep.01"; not years, resolutions or codecs.
var absNum = regexp.MustCompile(`(?i)(?:^|[\s._\-\[(#]|ep\.?|e)(\d{1,4})(?:v\d)?(?:$|[\s._\-\])])`)

// IsAbsolute reports whether name is absolute episode n (anime numbering:
// "Dragon Ball - 001", "[Group] Show 01 [1080p]"). Numbers that are a
// resolution, codec or year are ignored.
func IsAbsolute(name string, n int) bool {
	base := path.Base(name)
	for _, m := range absNum.FindAllStringSubmatchIndex(base, -1) {
		num := base[m[2]:m[3]]
		v, _ := strconv.Atoi(num)
		if v != n {
			continue
		}
		after := base[m[3]:]
		if len(after) > 0 && (after[0] == 'p' || after[0] == 'P') {
			continue // 1080p
		}
		if len(num) == 4 && v >= 1900 && v <= 2100 {
			continue // a year
		}
		if v == 264 || v == 265 {
			continue
		}
		return true
	}
	return false
}

// Is reports whether name holds season s, episode e (multi-episode files
// such as S02E03E04 or S02E02-E04 count for each episode they hold).
func Is(name string, s, e int) bool {
	base := path.Base(name)
	for _, m := range sxe.FindAllStringSubmatch(base, -1) {
		ms, _ := strconv.Atoi(m[1])
		from, _ := strconv.Atoi(m[2])
		to := from
		if more := num.FindAllString(m[3], -1); len(more) > 0 {
			to, _ = strconv.Atoi(more[len(more)-1])
		}
		if ms == s && e >= from && e <= to {
			return true
		}
	}
	for _, m := range nx.FindAllStringSubmatch(base, -1) {
		ms, _ := strconv.Atoi(m[1])
		me, _ := strconv.Atoi(m[2])
		if ms == s && me == e {
			return true
		}
	}
	return false
}
