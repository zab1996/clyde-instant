package pms

import (
	"context"
	"net/http"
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

func (s *Server) homeHubs(w http.ResponseWriter, r *http.Request) {
	c := Container(A("allowSync", false), A("identifier", libraryProvider))
	c.Add(s.continueHub(r.Context(), "/hubs/home/continueWatching", "home.continue"))
	for _, hr := range homeRows {
		c.Add(s.rowHub(r.Context(), hr.row, "/hubs/home/row/"+hr.row, hr.title, hr.identifier))
	}
	for _, tr := range tvRows {
		c.Add(s.tvRowHub(r.Context(), tr.row, tr.title, "home.tv."+tr.row))
	}
	writeNode(w, r, c)
}

func (s *Server) sectionHubs(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") == strconv.Itoa(tvSectionID) && s.TV != nil {
		s.tvSectionHubs(w, r)
		return
	}
	c := Container(A("allowSync", false), A("identifier", libraryProvider), A("librarySectionID", moviesSectionID),
		A("librarySectionTitle", "Movies"), A("librarySectionUUID", s.sectionUUID()))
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
