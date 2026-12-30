package config

import (
	"slices"
	"strings"
)

// LibraryRow is one row of a Plex library's home (Movies or TV Shows), in
// the order shown. Built-in kinds need nothing else; discover kinds use the
// fields after Kind.
type LibraryRow struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Kind    string `json:"kind"`
	Enabled bool   `json:"enabled"` // shown in its library
	// Home shows it on Plex's Home as well, whether or not its library does;
	// nil: as Home was before this could be chosen (OnHome).
	Home *bool `json:"home,omitempty"`
	// HomeTitle is its name on Home when that differs from Title: a row
	// renamed while Home still had names of its own (keepHome).
	HomeTitle string `json:"home_title,omitempty"`

	Genre    int    `json:"genre,omitempty"`     // TMDB genre id
	Provider int    `json:"provider,omitempty"`  // TMDB watch provider id (Netflix 8, ...)
	YearFrom int    `json:"year_from,omitempty"` // release/first-air year range
	YearTo   int    `json:"year_to,omitempty"`
	Sort     string `json:"sort,omitempty"` // popular, rating, newest
	MinVotes int    `json:"min_votes,omitempty"`
	Language string `json:"language,omitempty"` // original language, ISO 639-1 (ko)
	Country  string `json:"country,omitempty"`  // country of origin, ISO 3166-1 (KR)
	List     string `json:"list,omitempty"`     // TMDB list id, or MDBList "user/list"
}

// OnHome reports whether the row, of section "movies" or "tv", is on Plex's
// Home. Continue Watching always is: Home has one for both libraries.
func (r LibraryRow) OnHome(section string) bool {
	switch {
	case r.Kind == "continue":
		return true
	case r.Home != nil:
		return *r.Home
	case r.ID != r.Kind: // added by hand
		return false
	case section == "tv":
		return r.Kind == "trending" || r.Kind == "popular"
	}
	return r.Kind == "mylist" || r.Kind == "trending" || r.Kind == "popular" || r.Kind == "recent"
}

// LibraryRows are the rows of both libraries. A nil list means the defaults;
// an empty one means no rows, so neither is dropped from the JSON.
type LibraryRows struct {
	Movies []LibraryRow `json:"movies"`
	TV     []LibraryRow `json:"tv"`
	// Users are the viewers with rows of their own, by plex.tv account id.
	Users map[string]UserRows `json:"users,omitempty"`
	// Region is the country streaming services are looked up in (US, GB...).
	Region string `json:"region,omitempty"`
	// HomeKept: keepHome has run, so a row missing from Home was taken off.
	HomeKept bool `json:"home_kept,omitempty"`
}

// UserRows are one viewer's own rows; a nil list follows everyone's.
type UserRows struct {
	Name   string       `json:"name"`
	Movies []LibraryRow `json:"movies"`
	TV     []LibraryRow `json:"tv"`
}

func cloneRows(rows []LibraryRow) []LibraryRow {
	if rows == nil {
		return nil
	}
	return append(make([]LibraryRow, 0, len(rows)), rows...)
}

func (r LibraryRows) clone() LibraryRows {
	out := LibraryRows{Movies: cloneRows(r.Movies), TV: cloneRows(r.TV), Region: r.Region, HomeKept: r.HomeKept}
	if r.Users != nil {
		out.Users = make(map[string]UserRows, len(r.Users))
		for id, u := range r.Users {
			out.Users[id] = UserRows{Name: u.Name, Movies: cloneRows(u.Movies), TV: cloneRows(u.TV)}
		}
	}
	return out
}

// keepHome carries over Plex's Home from versions where it did not follow
// these rows: a row of Home that was removed from its library comes back
// switched off there, and a renamed one keeps its old name on Home. Once.
func (r *LibraryRows) keepHome() {
	if r.HomeKept {
		return
	}
	r.HomeKept = true
	r.Movies, r.TV = withHome(r.Movies, "movies"), withHome(r.TV, "tv")
	for id, u := range r.Users {
		u.Movies, u.TV = withHome(u.Movies, "movies"), withHome(u.TV, "tv")
		r.Users[id] = u
	}
}

func withHome(rows []LibraryRow, section string) []LibraryRow {
	if rows == nil {
		return nil // the defaults
	}
	defaults := DefaultMovieRows()
	if section == "tv" {
		defaults = DefaultTVRows()
	}
	rows, next := cloneRows(rows), 0
	for _, d := range defaults {
		if d.Kind == "continue" || !d.OnHome(section) {
			continue
		}
		at := slices.IndexFunc(rows, func(r LibraryRow) bool { return r.ID == d.ID })
		if at < 0 {
			on := true
			d.Enabled, d.Home = false, &on
			rows, at = slices.Insert(rows, next, d), next
		} else if rows[at].Home == nil && rows[at].Title != d.Title {
			rows[at].HomeTitle = d.Title
		}
		next = at + 1
	}
	return rows
}

// RowsForUser is what a viewer sees in a library, and whether those rows are
// their own rather than everyone's. user "" is everyone.
func (c Config) RowsForUser(section, user string) (rows []LibraryRow, own bool) {
	if u, ok := c.Rows.Users[user]; ok && user != "" {
		rows = u.Movies
		if section == "tv" {
			rows = u.TV
		}
		if rows != nil {
			return rows, true
		}
	}
	return c.RowsFor(section), false
}

// SetRows saves a library's rows for everyone (user "") or one viewer. nil
// goes back to the defaults, or for a viewer to everyone's rows.
func (c *Config) SetRows(section, user, name string, rows []LibraryRow) {
	if user == "" {
		if section == "tv" {
			c.Rows.TV = rows
		} else {
			c.Rows.Movies = rows
		}
		return
	}
	u := c.Rows.Users[user]
	if name != "" {
		u.Name = name
	}
	if section == "tv" {
		u.TV = rows
	} else {
		u.Movies = rows
	}
	if u.Movies == nil && u.TV == nil {
		delete(c.Rows.Users, user)
		return
	}
	if c.Rows.Users == nil {
		c.Rows.Users = map[string]UserRows{}
	}
	c.Rows.Users[user] = u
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
	{"new_episodes", "New Episodes", "New episodes of shows each viewer watches, as they air.", false, true, true},
	{"trending", "Trending", "TMDB's trending this week.", true, true, true},
	{"popular", "Popular", "TMDB's most popular right now.", true, true, true},
	{"top_rated", "Top Rated", "TMDB's best rated of all time.", true, true, true},
	{"new_digital", "New on Digital", "Movies that came out to stream or buy in the last three months.", true, false, true},
	{"airing_today", "Airing Today", "Episodes airing today.", false, true, true},
	{"on_the_air", "On the Air", "Shows with an episode this week.", false, true, true},
	{"genre", "Genre", "Popular titles of one genre.", true, true, false},
	{"provider", "Streaming service", "What a service (Netflix, Disney+...) carries in your region.", true, true, false},
	{"decade", "Years", "Popular titles from a range of years (a decade).", true, true, false},
	{"discover", "Custom mix", "Genre, service, language, country, years, sort and minimum votes together.", true, true, false},
	{"tmdb_list", "TMDB list", "A public list on themoviedb.org, by its number.", true, true, false},
	{"mdblist", "MDBList list", "A public list on mdblist.com, by its address.", true, true, false},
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
		{ID: "new_episodes", Title: "New Episodes", Kind: "new_episodes", Enabled: true},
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
