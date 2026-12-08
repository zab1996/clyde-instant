package webui

import (
	"fmt"
	"strconv"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/rank"
)

// Template helpers: numbers, sizes and times as people read them.

// humanBytes formats a byte count (int64 or float64) with binary units:
// 1.4 GB, 820 MB.
func humanBytes(v any) string {
	var n float64
	switch x := v.(type) {
	case int64:
		n = float64(x)
	case float64:
		n = x
	}
	units := []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for n >= 1024 && i < len(units)-1 {
		n /= 1024
		i++
	}
	if i == 0 {
		return strconv.FormatFloat(n, 'f', 0, 64) + " B"
	}
	return strconv.FormatFloat(n, 'f', 1, 64) + " " + units[i]
}

// clock formats milliseconds as h:mm:ss (or m:ss under an hour).
func clock(ms int64) string {
	t := ms / 1000
	if t >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", t/3600, t/60%60, t%60)
	}
	return fmt.Sprintf("%d:%02d", t/60, t%60)
}

func poster(m *catalog.Movie) string {
	if m == nil || m.PosterPath == "" {
		return ""
	}
	return "https://image.tmdb.org/t/p/w185" + m.PosterPath
}

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return t.Format("Jan 2 15:04")
}

// otherScore is everything in a total not shown in its own column, so the
// columns add up.
func otherScore(b rank.Breakdown) float64 {
	return b.HDR + b.Country + b.ContentType + b.SeasonMatch + b.EpisodeMatch + b.Pack + b.LanguageCodePenalty + b.ForeignLanguagePenalty +
		b.ExtraAudioBonus + b.AudioDescriptionPenalty + b.ScraperPriority + b.VersionScraperPriority
}

func toInt64(v any) int64 {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		return int64(n)
	}
	return 0
}
