package rank

import (
	"fmt"
	"regexp"

	"github.com/zab1996/clyde-instant/internal/epmatch"
)

// EpisodeTarget is the episode wanted and how many episodes each season
// has (for sizing packs per episode).
type EpisodeTarget struct {
	Season, Episode int
	SeasonCounts    map[int]int
	Anime           bool
	Absolute        int // anime: episode counted from the start of the show
}

// completeRe is "complete series" in the languages packs are named in.
var completeRe = regexp.MustCompile(`(?i)\b(complete|completa|completo|kompletna|komplett|int[eé]grale|compl[eè]te)\b`)

func episodeGate(c *Candidate, t EpisodeTarget) string {
	var seasons, episodes []int
	for _, s := range c.SeasonInfo.Seasons {
		if n, ok := s.(int); ok {
			seasons = append(seasons, n)
		}
	}
	for _, e := range c.SeasonInfo.Episodes {
		if n, ok := e.(int); ok {
			episodes = append(episodes, n)
		}
	}
	c.NumItems, c.Pack, c.FileMatch = 1, false, false
	// The scraper pointed at one file: if that file is the episode, the
	// release is that episode whatever the torrent's name says.
	if c.File != "" && (epmatch.Is(c.File, t.Season, t.Episode) || (t.Absolute > 0 && epmatch.IsAbsolute(c.File, t.Absolute))) {
		c.FileMatch = true
		return ""
	}
	if t.Anime && t.Absolute > 0 && containsInt(episodes, t.Absolute) && len(seasons) <= 1 {
		return "" // absolute numbering: "[Group] Show - 001"
	}
	complete := c.Parsed.Complete || completeRe.MatchString(c.Title)
	switch {
	case len(seasons) == 0 && len(episodes) == 0:
		if !complete {
			return "No season or episode info"
		}
		c.Pack, c.NumItems = true, 0
		for s, n := range t.SeasonCounts {
			if s > 0 {
				c.NumItems += n
			}
		}
	case len(seasons) > 0 && !containsInt(seasons, t.Season):
		return fmt.Sprintf("Season mismatch: %s (wanted %d)", pyIntList(seasons), t.Season)
	case len(episodes) > 0:
		if !containsInt(episodes, t.Episode) {
			return fmt.Sprintf("Episode mismatch: %s (wanted %d)", pyIntList(episodes), t.Episode)
		}
		if len(episodes) > 1 {
			c.Pack, c.NumItems = true, len(episodes)
		}
	default: // season pack(s)
		c.Pack, c.NumItems = true, 0
		for _, s := range seasons {
			c.NumItems += t.SeasonCounts[s]
		}
	}
	if c.NumItems < 1 {
		c.NumItems = 1
	}
	return ""
}
