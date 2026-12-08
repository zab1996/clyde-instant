package config

import "strings"

// LibraryRow is one row of a Plex library's home (Movies or TV Shows), in
// the order shown. Built-in kinds need nothing else; discover kinds use the
// fields after Kind.
type LibraryRow struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Kind    string `json:"kind"`
	Enabled bool   `json:"enabled"`

	Genre    int    `json:"genre,omitempty"`     // TMDB genre id
	Provider int    `json:"provider,omitempty"`  // TMDB watch provider id (Netflix 8, ...)
	YearFrom int    `json:"year_from,omitempty"` // release/first-air year range
	YearTo   int    `json:"year_to,omitempty"`
	Sort     string `json:"sort,omitempty"` // popular, rating, newest
	MinVotes int    `json:"min_votes,omitempty"`
	List     string `json:"list,omitempty"` // TMDB list id
}

// LibraryRows are the rows of both libraries; nil lists mean the defaults.
type LibraryRows struct {
	Movies []LibraryRow `json:"movies,omitempty"`
	TV     []LibraryRow `json:"tv,omitempty"`
	// Region is the country streaming services are looked up in (US, GB...).
	Region string `json:"region,omitempty"`
}

// RowKind describes a kind of row for the settings page.
type RowKind struct {
	Kind, Label, Help string
	Movies, TV        bool
	Builtin           bool // no settings of its own
}

// RowKinds are the rows that can be added, in the order offered.
var RowKinds = []RowKind{
	{"continue", "Continue Watching", "What each viewer has started.", true, true, true},
	{"watchlist", "Your Watchlist", "Each viewer's own Plex watchlist.", true, true, true},
	{"mylist", "My List", "The owner's watchlist and lists (Settings).", true, false, true},
	{"recent", "Recently Added", "Movies pinned in the Library page.", true, false, true},
	{"trending", "Trending", "TMDB's trending this week.", true, true, true},
	{"popular", "Popular", "TMDB's most popular right now.", true, true, true},
	{"top_rated", "Top Rated", "TMDB's best rated of all time.", true, true, true},
	{"new_digital", "New on Digital", "Movies that came out to stream or buy in the last three months.", true, false, true},
	{"airing_today", "Airing Today", "Episodes airing today.", false, true, true},
	{"on_the_air", "On the Air", "Shows with an episode this week.", false, true, true},
	{"genre", "Genre", "Popular titles of one genre.", true, true, false},
	{"provider", "Streaming service", "What a service (Netflix, Disney+...) carries in your region.", true, true, false},
	{"decade", "Years", "Popular titles from a range of years (a decade).", true, true, false},
	{"discover", "Custom mix", "Genre, service, years, sort and minimum votes together.", true, true, false},
	{"tmdb_list", "TMDB list", "A public list on themoviedb.org, by its number.", true, true, false},
}

// KindOf finds a row kind.
func KindOf(kind string) (RowKind, bool) {
	for _, k := range RowKinds {
		if k.Kind == kind {
			return k, true
		}
	}
	return RowKind{}, false
}

// DefaultMovieRows and DefaultTVRows are a fresh install's rows.
func DefaultMovieRows() []LibraryRow {
	return []LibraryRow{
		{ID: "continue", Title: "Continue Watching", Kind: "continue", Enabled: true},
		{ID: "watchlist", Title: "Your Watchlist", Kind: "watchlist", Enabled: true},
		{ID: "mylist", Title: "My List", Kind: "mylist", Enabled: true},
		{ID: "trending", Title: "Trending Now", Kind: "trending", Enabled: true},
		{ID: "new_digital", Title: "New on Digital", Kind: "new_digital", Enabled: true},
		{ID: "popular", Title: "Popular Movies", Kind: "popular", Enabled: true},
		{ID: "top_rated", Title: "Top Rated Movies", Kind: "top_rated", Enabled: true},
		{ID: "recent", Title: "Recently Added Movies", Kind: "recent", Enabled: true},
	}
}

func DefaultTVRows() []LibraryRow {
	return []LibraryRow{
		{ID: "continue", Title: "Continue Watching", Kind: "continue", Enabled: true},
		{ID: "watchlist", Title: "Your Watchlist", Kind: "watchlist", Enabled: true},
		{ID: "trending", Title: "Trending Shows", Kind: "trending", Enabled: true},
		{ID: "on_the_air", Title: "On the Air", Kind: "on_the_air", Enabled: true},
		{ID: "popular", Title: "Popular Shows", Kind: "popular", Enabled: true},
		{ID: "top_rated", Title: "Top Rated Shows", Kind: "top_rated", Enabled: true},
	}
}

// RowsFor is a library's rows: "movies" or "tv".
func (c Config) RowsFor(section string) []LibraryRow {
	if section == "tv" {
		if c.Rows.TV != nil {
			return c.Rows.TV
		}
		return DefaultTVRows()
	}
	if c.Rows.Movies != nil {
		return c.Rows.Movies
	}
	return DefaultMovieRows()
}

// RowRegion is the streaming-service region (default US).
func (c Config) RowRegion() string {
	if r := strings.ToUpper(strings.TrimSpace(c.Rows.Region)); len(r) == 2 {
		return r
	}
	return "US"
}
