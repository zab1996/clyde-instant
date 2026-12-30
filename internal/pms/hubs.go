package pms

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Plex's rows (hubs): Home, the Movies library and their "see all" lists.

// rowHub renders one home row as a PMS hub.
func (s *Server) rowHub(ctx context.Context, row, key, title, identifier string) *Node {
	movies := s.Catalog.Row(ctx, row)
	if len(movies) == 0 {
		return nil
	}
	hub := N("Hub", "Hub", A("hubKey", ""), A("key", key), A("title", title),
		A("type", "movie"), A("hubIdentifier", identifier), A("context", "hub."+identifier),
		A("size", len(movies)), A("more", false), A("style", "shelf"), A("promoted", true))
	for _, m := range movies {
		hub.Add(s.movieNode(ctx, m, false))
	}
	return hub
}

var homeRows = []struct{ row, title, identifier string }{
	{"mylist", "My List", "home.mylist"},
	{"trending", "Trending Now", "home.trending"},
	{"popular", "Popular Movies", "home.popular"},
	{"recent", "Recently Added Movies", "home.movies.recent"},
}

// directories reads a list of library ids (contentDirectoryID=1,2). Without
// one, every library is meant.
func directories(r *http.Request, param string) (ids []string) {
	for _, id := range strings.Split(r.URL.Query().Get(param), ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// wantsSection reports whether a request is about a library.
func wantsSection(r *http.Request, section int) bool {
	ids := directories(r, "contentDirectoryID")
	return len(ids) == 0 || slices.Contains(ids, strconv.Itoa(section))
}

// wantsContinue reports whether Home's Continue Watching belongs in this
// answer: Plex's apps ask for it apart (excludeContinueWatching), and one
// that asks library by library gets it with the first pinned one only.
func wantsContinue(r *http.Request) bool {
	if v := r.URL.Query().Get("excludeContinueWatching"); v == "1" || v == "true" {
		return false
	}
	asked, pinned := directories(r, "contentDirectoryID"), directories(r, "pinnedContentDirectoryID")
	return len(asked) == 0 || len(pinned) == 0 || slices.Contains(asked, pinned[0])
}

// homeHubs is Home: /hubs, and /hubs/promoted for Plex's own apps, which
// name the pinned libraries whose rows they want.
func (s *Server) homeHubs(w http.ResponseWriter, r *http.Request) {
	c := Container(A("allowSync", false), A("identifier", libraryProvider))
	want := hubsWanted(r)
	if want("home.continue") && wantsContinue(r) {
		c.Add(s.continueHub(r.Context(), "/hubs/home/continueWatching", "home.continue"))
	}
	if s.HomeRows != nil {
		// Asked only for Continue Watching (Plezy): the rows need not be built.
		if !onlyContinue(r) {
			for _, hub := range s.homeRowHubs(r, want) {
				c.Add(hub)
			}
		}
		writeNode(w, r, c)
		return
	}
	for _, hr := range homeRows {
		if want(hr.identifier) && wantsSection(r, moviesSectionID) {
			c.Add(s.rowHub(r.Context(), hr.row, "/hubs/home/row/"+hr.row, hr.title, hr.identifier))
		}
	}
	for _, tr := range tvRows {
		if want("home.tv."+tr.row) && wantsSection(r, tvSectionID) {
			c.Add(s.tvRowHub(r.Context(), tr.row, tr.title, "home.tv."+tr.row))
		}
	}
	writeNode(w, r, c)
}

// hubsWanted reads /hubs?identifier=a,b: apps ask for only some rows
// (Plezy builds Continue Watching from identifier=home.continue,home.ondeck
// and lists every item it gets back). No identifier: every row.
func hubsWanted(r *http.Request) func(string) bool {
	ids := hubIDs(r)
	return func(id string) bool { return len(ids) == 0 || slices.Contains(ids, id) }
}

func onlyContinue(r *http.Request) bool {
	ids := hubIDs(r)
	return len(ids) > 0 && !slices.ContainsFunc(ids, func(id string) bool { return id != "home.continue" && id != "home.ondeck" })
}

func hubIDs(r *http.Request) (ids []string) {
	for _, v := range r.URL.Query()["identifier"] {
		for _, id := range strings.Split(v, ",") {
			if id = strings.TrimSpace(id); id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// keepWantedHubs drops the hubs an identifier= filter did not ask for.
func keepWantedHubs(r *http.Request, c *Node) {
	want := hubsWanted(r)
	c.Children = slices.DeleteFunc(c.Children, func(n *Node) bool {
		if n == nil || n.Tag != "Hub" {
			return false
		}
		for _, a := range n.Attrs {
			if a.Key == "hubIdentifier" {
				id, _ := a.Value.(string)
				return !want(id)
			}
		}
		return false
	})
}

func (s *Server) sectionHubs(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") == strconv.Itoa(tvSectionID) && s.TV != nil {
		s.tvSectionHubs(w, r)
		return
	}
	c := Container(A("allowSync", false), A("identifier", libraryProvider), A("librarySectionID", moviesSectionID),
		A("librarySectionTitle", s.moviesName()), A("librarySectionUUID", s.sectionUUID()))
	if s.LibraryRows != nil {
		for _, hub := range s.rowHubs(r, "movies") {
			c.Add(hub)
		}
		writeNode(w, r, c)
		return
	}
	if hub := s.continueHubFor(r.Context(), "/library/sections/1/onDeck", "movie.inprogress", moviesSectionID); hub != nil {
		c.Add(hub)
	}
	if s.Watchlist != nil {
		if movies, _ := s.Watchlist(r.Context(), token(r)); len(movies) > 0 {
			hub := N("Hub", "Hub", A("hubKey", ""), A("key", "/hubs/watchlist/movies"), A("title", "Your Watchlist"),
				A("type", "movie"), A("hubIdentifier", "movie.watchlist"), A("context", "hub.movie.watchlist"),
				A("size", len(movies)), A("more", false), A("style", "shelf"), A("promoted", true))
			for _, m := range movies {
				hub.Add(s.movieNode(r.Context(), m, false))
			}
			c.Add(hub)
		}
	}
	for _, hr := range homeRows {
		c.Add(s.rowHub(r.Context(), hr.row, "/hubs/home/row/"+hr.row, hr.title, "movie."+hr.row))
	}
	writeNode(w, r, c)
}

// rowItems serves the full list behind a home row's "see all".
func (s *Server) rowItems(w http.ResponseWriter, r *http.Request) {
	c := s.sectionContainer(r.PathValue("row"))
	movies, paging := page(r, s.Catalog.Row(r.Context(), r.PathValue("row")))
	c.Attrs = append(c.Attrs, paging...)
	for _, m := range movies {
		c.Add(s.movieNode(r.Context(), m, false))
	}
	writeNode(w, r, c)
}

func (s *Server) recentlyAddedHub(w http.ResponseWriter, r *http.Request) {
	c := Container(A("allowSync", false), A("identifier", libraryProvider))
	movies, paging := page(r, s.Catalog.Row(r.Context(), "recent"))
	c.Attrs = append(c.Attrs, paging...)
	for _, m := range movies {
		c.Add(s.movieNode(r.Context(), m, false))
	}
	writeNode(w, r, c)
}

func (s *Server) recentlyAdded(w http.ResponseWriter, r *http.Request) { s.recentlyAddedHub(w, r) }

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("query")))
	hub := N("Hub", "Hub", A("title", "Movies"), A("type", "movie"), A("hubIdentifier", "movie"),
		A("context", ""), A("more", false), A("style", "shelf"))
	n := 0
	for _, m := range s.Catalog.Search(r.Context(), q) {
		hub.Add(s.movieNode(r.Context(), m, false))
		n++
	}
	hub.Set("size", n)
	c := Container(A("identifier", libraryProvider)).Add(hub)
	if sh := s.showSearchHub(r.Context(), q); sh != nil {
		c.Add(sh)
	}
	writeNode(w, r, c)
}

// librarySearch is /library/search, which newer apps (Plezy, Plex's own)
// use instead of /hubs/search: each title wrapped in a SearchResult with a
// score, limited to the searchTypes asked for (movies, tv).
func (s *Server) librarySearch(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("query")))
	movies, shows := true, true
	if types := strings.ToLower(strings.Join(r.URL.Query()["searchTypes"], ",")); types != "" {
		movies = strings.Contains(types, "movie")
		shows = strings.Contains(types, "tv") || strings.Contains(types, "show")
	}
	limit := 50
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 {
		limit = min(n, 200)
	}
	var items []*Node
	if q != "" && movies {
		for _, m := range s.Catalog.Search(r.Context(), q) {
			items = append(items, s.movieNode(r.Context(), m, false))
		}
	}
	if q != "" && shows && s.TV != nil {
		for _, sh := range s.TV.SearchShows(r.Context(), q) {
			items = append(items, s.showNode(r.Context(), sh))
		}
	}
	c := Container(A("identifier", libraryProvider))
	for i, it := range items {
		if i >= limit {
			break
		}
		it.Single = true // "Metadata" is one object inside its SearchResult
		c.Add(N("SearchResult", "SearchResult", A("score", max(0.05, 1-float64(i)*0.01))).Add(it))
	}
	writeNode(w, r, c)
}

// emptyList answers lists this server has nothing in (a section's sort and
// filter options): an empty container, not a 404 that some apps show as an
// error.
func (s *Server) emptyList(w http.ResponseWriter, r *http.Request) {
	writeNode(w, r, Container())
}

// watchlistMovies is the "see all" list of the Movies watchlist row.
func (s *Server) watchlistMovies(w http.ResponseWriter, r *http.Request) {
	c := s.sectionContainer("Your Watchlist")
	if s.Watchlist != nil {
		movies, _ := s.Watchlist(r.Context(), token(r))
		items, paging := page(r, movies)
		c.Attrs = append(c.Attrs, paging...)
		for _, m := range items {
			c.Add(s.movieNode(r.Context(), m, false))
		}
	}
	writeNode(w, r, c)
}
