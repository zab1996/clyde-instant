package pms

import (
	"context"
	"net/http"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// LibraryRow is one row of a library's home as configured: Kind "continue"
// is Plex's Continue Watching (built here); others carry their titles. A TV
// row with Movies holds episodes.
type LibraryRow struct {
	ID, Title, Kind string
	Movies          []*catalog.Movie
	Shows           []*catalog.Show
}

// rowHubs builds a library's hubs from its configured rows.
func (s *Server) rowHubs(r *http.Request, section string) []*Node {
	ctx := r.Context()
	var hubs []*Node
	for _, row := range s.LibraryRows(ctx, section, token(r)) {
		if row.Kind == "continue" {
			if section == "tv" {
				hubs = append(hubs, s.continueHubFor(ctx, "/library/sections/2/onDeck", "tv.inprogress", tvSectionID))
			} else {
				hubs = append(hubs, s.continueHubFor(ctx, "/library/sections/1/onDeck", "movie.inprogress", moviesSectionID))
			}
			continue
		}
		if hub := s.libraryRowHub(ctx, section, row); hub != nil {
			hubs = append(hubs, hub)
		}
	}
	return hubs
}

func (s *Server) libraryRowHub(ctx context.Context, section string, row LibraryRow) *Node {
	typ, n := "movie", len(row.Movies)
	switch {
	case section == "tv" && len(row.Movies) > 0:
		typ = "episode" // New Episodes
	case section == "tv":
		typ, n = "show", len(row.Shows)
	}
	if n == 0 {
		return nil
	}
	ident := section + "." + row.ID
	hub := N("Hub", "Hub", A("hubKey", ""), A("key", "/hubs/rows/"+section+"/"+row.ID), A("title", row.Title),
		A("type", typ), A("hubIdentifier", ident), A("context", "hub."+ident),
		A("size", n), A("more", false), A("style", "shelf"), A("promoted", true))
	for _, m := range row.Movies {
		hub.Add(s.movieNode(ctx, m, false))
	}
	for _, sh := range row.Shows {
		hub.Add(s.showNode(ctx, sh))
	}
	return hub
}

// libraryRowItems is a row's "see all" list.
func (s *Server) libraryRowItems(w http.ResponseWriter, r *http.Request) {
	section, id := r.PathValue("section"), r.PathValue("id")
	if s.LibraryRows == nil {
		http.NotFound(w, r)
		return
	}
	for _, row := range s.LibraryRows(r.Context(), section, token(r)) {
		if row.ID != id {
			continue
		}
		if section == "tv" && len(row.Movies) > 0 {
			c := s.tvContainer(row.Title).Set("viewGroup", "episode")
			items, paging := page(r, row.Movies)
			c.Attrs = append(c.Attrs, paging...)
			for _, m := range items {
				c.Add(s.movieNode(r.Context(), m, false))
			}
			writeNode(w, r, c)
			return
		}
		if section == "tv" {
			c := s.tvContainer(row.Title)
			items, paging := page(r, row.Shows)
			c.Attrs = append(c.Attrs, paging...)
			for _, sh := range items {
				c.Add(s.showNode(r.Context(), sh))
			}
			writeNode(w, r, c)
			return
		}
		c := s.sectionContainer(row.Title)
		items, paging := page(r, row.Movies)
		c.Attrs = append(c.Attrs, paging...)
		for _, m := range items {
			c.Add(s.movieNode(r.Context(), m, false))
		}
		writeNode(w, r, c)
		return
	}
	// A row switched off or removed: Plex Web goes on asking for the ones it
	// knew.
	empty(w, r)
}
