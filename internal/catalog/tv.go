package catalog

// ratingKeys for TV encode the TMDB show id, season and episode, so any
// key can be rebuilt from TMDB without a database. Movies keep
// 10M+tmdb. Plex apps accept keys up to 2^53.
const (
	showKeyBase    = 2_000_000_000_000_000
	seasonKeyBase  = 3_000_000_000_000_000
	episodeKeyBase = 4_000_000_000_000_000
	keyKindSpan    = 1_000_000_000_000_000
)

type KeyKind int

const (
	KindOther KeyKind = iota
	KindShow
	KindSeason
	KindEpisode
)

func ShowKey(tmdb int) int           { return showKeyBase + tmdb }
func SeasonKey(tmdb, season int) int { return seasonKeyBase + tmdb*1_000 + season }
func EpisodeKey(tmdb, s, e int) int  { return episodeKeyBase + tmdb*10_000_000 + s*10_000 + e }

// ParseKey splits a TV ratingKey; KindOther for movies and unknown keys.
func ParseKey(id int) (kind KeyKind, tmdb, season, episode int) {
	switch {
	case id >= episodeKeyBase && id < episodeKeyBase+keyKindSpan:
		p := id - episodeKeyBase
		return KindEpisode, p / 10_000_000, p / 10_000 % 1_000, p % 10_000
	case id >= seasonKeyBase && id < seasonKeyBase+keyKindSpan:
		p := id - seasonKeyBase
		return KindSeason, p / 1_000, p % 1_000, 0
	case id >= showKeyBase && id < showKeyBase+keyKindSpan:
		return KindShow, id - showKeyBase, 0, 0
	}
	return KindOther, 0, 0, 0
}

// Show is a TV series, browsable but not itself playable.
type Show struct {
	ID, TMDBID       int
	IMDbID           string
	TVDBID           int
	Title            string
	Year             int
	Summary          string
	Studio           string // network
	Released         string // first air date
	Genres           []string
	OriginalLanguage string
	PosterPath       string // TMDB image paths
	ArtPath          string
	Runtime          int    // typical episode minutes, 0 if unknown
	Anime            bool   // Japanese animation: absolute numbering, Kitsu
	ContentRating    string // US age rating, e.g. "TV-14"
	Cast             []Person
	Creators         []string
	AddedAt          int64
	Seasons          []*Season // numbered seasons; specials (0) left out
	// The latest episode that has aired, as TMDB says; empty date when none.
	LastAired                         string // YYYY-MM-DD
	LastAiredSeason, LastAiredEpisode int
}

// Season is one season of a show.
type Season struct {
	ID       int
	Show     *Show
	Number   int
	Title    string
	Summary  string
	AirDate  string
	Poster   string // TMDB path; the show's when empty
	Episodes int    // count from the show's season list
}

// SeasonCounts is episodes per season, for sizing packs.
func (s *Show) SeasonCounts() map[int]int {
	out := map[int]int{}
	for _, se := range s.Seasons {
		out[se.Number] = se.Episodes
	}
	return out
}

// Absolute is an episode's number counted from the start of the show
// (anime releases are numbered this way).
func (s *Show) Absolute(season, episode int) int {
	n := episode
	for _, se := range s.Seasons {
		if se.Number < season {
			n += se.Episodes
		}
	}
	return n
}

// Season returns season n, or nil.
func (s *Show) Season(n int) *Season {
	for _, se := range s.Seasons {
		if se.Number == n {
			return se
		}
	}
	return nil
}
