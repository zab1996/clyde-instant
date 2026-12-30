package pms

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

const (
	tvSectionID  = 2
	tvSectionKey = "/library/sections/2"
)

// TVLibrary is what the TV section browses. Episodes themselves come from
// Library.Get (their keys encode show, season and episode).
type TVLibrary interface {
	Show(ctx context.Context, tmdbID int) *catalog.Show
	Episodes(ctx context.Context, s *catalog.Show, season int) []*catalog.Movie
	ShowRow(ctx context.Context, name string) []*catalog.Show
	AllShows(ctx context.Context) []*catalog.Show
	SearchShows(ctx context.Context, q string) []*catalog.Show
}

var tvRows = []struct{ row, title string }{
	{"trending", "Trending Shows"},
	{"popular", "Popular Shows"},
}

func (s *Server) tvSectionDirectory() *Node {
	return N("Directory", "Directory",
		A("allowSync", false), A("art", "/:/resources/show-fanart.jpg"), A("composite", ""),
		A("filters", true), A("refreshing", false), A("thumb", "/:/resources/show.png"),
		A("key", strconv.Itoa(tvSectionID)), A("type", "show"), A("title", s.tvName()),
		A("agent", "tv.plex.agents.series"), A("scanner", "Plex TV Series"), A("language", "en-US"),
		A("uuid", s.tvSectionUUID()), A("updatedAt", s.latestAdded()), A("createdAt", s.latestAdded()),
		A("scannedAt", s.latestAdded()), A("content", true), A("directory", true),
		A("contentChangedAt", s.latestAdded()), A("hidden", 0))
}

// tvProviderSection is the TV section as /media/providers lists it.
func (s *Server) tvProviderSection() *Node {
	return N("Directory", "Directory", A("agent", "tv.plex.agents.series"), A("language", "en-US"),
		A("refreshing", false), A("scanner", "Plex TV Series"), A("uuid", s.tvSectionUUID()),
		A("id", strconv.Itoa(tvSectionID)), A("key", tvSectionKey),
		A("hubKey", "/hubs/sections/2"), A("type", "show"), A("title", s.tvName()),
		A("updatedAt", s.latestAdded()), A("scannedAt", s.latestAdded())).Add(
		N("Pivot", "Pivot", A("id", "recommended"), A("key", "/hubs/sections/2"), A("type", "hub"),
			A("title", "Recommended"), A("context", "content.discover"), A("symbol", "star")),
		N("Pivot", "Pivot", A("id", "library"), A("key", "/library/sections/2/all?type=2"), A("type", "list"),
			A("title", "Library"), A("context", "content.library"), A("symbol", "library")))
}

func (s *Server) tvContainer(title2 string) *Node {
	return Container(A("allowSync", false), A("art", "/:/resources/show-fanart.jpg"),
		A("identifier", libraryProvider), A("librarySectionID", tvSectionID),
		A("librarySectionTitle", s.tvName()), A("librarySectionUUID", s.tvSectionUUID()),
		A("mediaTagPrefix", mediaTagPrefix), A("mediaTagVersion", mediaTagVersion),
		A("thumb", "/:/resources/show.png"), A("title1", s.tvName()), A("title2", title2),
		A("viewGroup", "show"), A("viewMode", 65592))
}

func showLeafCount(sh *catalog.Show) int {
	n := 0
	for _, se := range sh.Seasons {
		n += se.Episodes
	}
	return n
}

func (s *Server) showNode(ctx context.Context, sh *catalog.Show) *Node {
	d := N("Directory", "Metadata",
		A("ratingKey", strconv.Itoa(sh.ID)), A("key", fmt.Sprintf("/library/metadata/%d/children", sh.ID)),
		A("guid", fmt.Sprintf("com.plexapp.agents.themoviedb://%d?lang=en", sh.TMDBID)),
		A("type", "show"), A("title", sh.Title), A("librarySectionTitle", s.tvName()),
		A("librarySectionID", tvSectionID), A("librarySectionKey", tvSectionKey),
		A("year", sh.Year), A("childCount", len(sh.Seasons)), A("leafCount", showLeafCount(sh)),
		A("viewedLeafCount", s.watchedLeaves(ctx, sh.TMDBID, -1)), A("addedAt", sh.AddedAt), A("updatedAt", sh.AddedAt))
	if sh.Summary != "" {
		d.Set("summary", sh.Summary)
	}
	if sh.Studio != "" {
		d.Set("studio", sh.Studio)
	}
	if sh.ContentRating != "" {
		d.Set("contentRating", sh.ContentRating)
	}
	if sh.Released != "" {
		d.Set("originallyAvailableAt", sh.Released)
	}
	if sh.Runtime > 0 {
		d.Set("duration", sh.Runtime*60000)
	}
	if sh.PosterPath != "" {
		d.Set("thumb", s.tvImage(sh.ID, "thumb", sh.AddedAt))
	}
	if sh.ArtPath != "" {
		d.Set("art", s.tvImage(sh.ID, "art", sh.AddedAt))
	}
	for i, g := range sh.Genres {
		d.Add(N("Genre", "Genre", A("id", i+1), A("filter", fmt.Sprintf("genre=%d", i+1)), A("tag", g)))
	}
	return d
}

func (s *Server) seasonNode(ctx context.Context, se *catalog.Season) *Node {
	sh := se.Show
	d := N("Directory", "Metadata",
		A("ratingKey", strconv.Itoa(se.ID)), A("key", fmt.Sprintf("/library/metadata/%d/children", se.ID)),
		A("parentRatingKey", strconv.Itoa(sh.ID)), A("parentKey", fmt.Sprintf("/library/metadata/%d", sh.ID)),
		A("parentTitle", sh.Title), A("parentYear", sh.Year),
		A("guid", fmt.Sprintf("com.plexapp.agents.themoviedb://%d/%d?lang=en", sh.TMDBID, se.Number)),
		A("type", "season"), A("title", se.Title), A("index", se.Number),
		A("librarySectionTitle", s.tvName()), A("librarySectionID", tvSectionID), A("librarySectionKey", tvSectionKey),
		A("leafCount", se.Episodes), A("viewedLeafCount", s.watchedLeaves(ctx, sh.TMDBID, se.Number)), A("addedAt", sh.AddedAt), A("updatedAt", sh.AddedAt))
	if se.Summary != "" {
		d.Set("summary", se.Summary)
	}
	if se.Poster != "" || sh.PosterPath != "" {
		d.Set("thumb", s.tvImage(se.ID, "thumb", sh.AddedAt))
	}
	if sh.PosterPath != "" {
		d.Set("parentThumb", s.tvImage(sh.ID, "thumb", sh.AddedAt))
	}
	if sh.ArtPath != "" {
		d.Set("art", s.tvImage(sh.ID, "art", sh.AddedAt))
	}
	return d
}

// episodeAttrs turns a movie node into an episode node: type, TV section,
// and the parent (season) and grandparent (show) fields Plex apps use.
func (s *Server) episodeAttrs(v *Node, m *catalog.Movie) {
	sh := m.Show
	seasonKey := catalog.SeasonKey(sh.TMDBID, m.Season)
	v.Set("type", "episode").Set("librarySectionTitle", s.tvName()).
		Set("librarySectionID", tvSectionID).Set("librarySectionKey", tvSectionKey).
		Set("guid", fmt.Sprintf("com.plexapp.agents.themoviedb://%d/%d/%d?lang=en", sh.TMDBID, m.Season, m.Number)).
		Set("index", m.Number).Set("parentIndex", m.Season).
		Set("parentRatingKey", strconv.Itoa(seasonKey)).Set("parentKey", fmt.Sprintf("/library/metadata/%d", seasonKey)).
		Set("parentTitle", fmt.Sprintf("Season %d", m.Season)).
		Set("grandparentRatingKey", strconv.Itoa(sh.ID)).Set("grandparentKey", fmt.Sprintf("/library/metadata/%d", sh.ID)).
		Set("grandparentTitle", sh.Title)
	if sh.ContentRating != "" {
		v.Set("contentRating", sh.ContentRating)
	}
	if sh.PosterPath != "" {
		v.Set("grandparentThumb", s.tvImage(sh.ID, "thumb", sh.AddedAt)).
			Set("parentThumb", s.tvImage(seasonKey, "thumb", sh.AddedAt))
	}
	if sh.ArtPath != "" {
		v.Set("grandparentArt", s.tvImage(sh.ID, "art", sh.AddedAt))
	}
}

// item returns the movie or episode a key names, as the one asking gets it.
func (s *Server) item(ctx context.Context, id int) *catalog.Movie {
	return s.view(ctx, s.libraryItem(ctx, id))
}

// libraryItem is the library's own item; episodes come from the TV library
// (their keys encode show, season and episode).
func (s *Server) libraryItem(ctx context.Context, id int) *catalog.Movie {
	if kind, tmdbID, season, ep := catalog.ParseKey(id); kind == catalog.KindEpisode {
		if s.TV == nil {
			return nil
		}
		sh := s.TV.Show(ctx, tmdbID)
		if sh == nil {
			return nil
		}
		for _, m := range s.TV.Episodes(ctx, sh, season) {
			if m.Number == ep {
				return m
			}
		}
		return nil
	}
	return s.Catalog.Get(ctx, id)
}

// tvItem finds the show or season a key names.
func (s *Server) tvItem(ctx context.Context, id int) (*catalog.Show, *catalog.Season) {
	if s.TV == nil {
		return nil, nil
	}
	kind, tmdbID, season, _ := catalog.ParseKey(id)
	if kind != catalog.KindShow && kind != catalog.KindSeason {
		return nil, nil
	}
	sh := s.TV.Show(ctx, tmdbID)
	if sh == nil {
		return nil, nil
	}
	if kind == catalog.KindShow {
		return sh, nil
	}
	if se := sh.Season(season); se != nil {
		return sh, se
	}
	return nil, nil
}

// tvMetadata serves /library/metadata/{id} for a show or season.
func (s *Server) tvMetadata(w http.ResponseWriter, r *http.Request, sh *catalog.Show, se *catalog.Season) {
	c := s.tvContainer(sh.Title)
	q := r.URL.Query()
	if se != nil {
		d := s.seasonNode(r.Context(), se)
		if q.Get("includeChildren") == "1" {
			kids := N("Children", "Children")
			kids.Single = true
			eps := s.TV.Episodes(r.Context(), sh, se.Number)
			for _, m := range eps {
				kids.Add(s.movieNode(r.Context(), m, false))
			}
			d.Add(kids.Set("size", len(eps)))
		}
		c.Add(d)
		writeNode(w, r, c)
		return
	}
	// The show page: seasons inline (includeChildren) and the episode its
	// Play button plays (includeOnDeck), as PMS sends them.
	d := s.showNode(r.Context(), sh)
	addCredits(d, sh.Cast, nil, sh.Creators)
	if q.Get("includeChildren") == "1" {
		kids := N("Children", "Children", A("size", len(sh.Seasons)))
		kids.Single = true
		for _, x := range sh.Seasons {
			kids.Add(s.seasonNode(r.Context(), x))
		}
		d.Add(kids)
	}
	if q.Get("includeOnDeck") == "1" {
		if ep := s.showOnDeck(r.Context(), sh); ep != nil {
			// PMS sends OnDeck.Metadata as one object, not a list; apps
			// build the show's Play request from its key.
			od := N("OnDeck", "OnDeck")
			od.Single = true
			item := s.movieNode(r.Context(), ep, false)
			item.Single = true
			d.Add(od.Add(item))
		}
	}
	c.Add(d)
	writeNode(w, r, c)
}

// children lists a show's seasons or a season's episodes.
func (s *Server) children(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	sh, se := s.tvItem(r.Context(), id)
	if sh == nil {
		http.NotFound(w, r)
		return
	}
	if se == nil {
		c := s.tvContainer(sh.Title).Set("key", strconv.Itoa(sh.ID)).Set("parentTitle", sh.Title).
			Set("parentYear", sh.Year).Set("parentIndex", 1).Set("viewGroup", "season")
		// Plex apps drop lists without paging info (totalSize/offset).
		seasons, paging := page(r, sh.Seasons)
		c.Attrs = append(c.Attrs, paging...)
		for _, x := range seasons {
			c.Add(s.seasonNode(r.Context(), x))
		}
		writeNode(w, r, c)
		return
	}
	c := s.tvContainer(se.Title).Set("key", strconv.Itoa(se.ID)).Set("parentIndex", se.Number).
		Set("grandparentTitle", sh.Title).Set("parentTitle", se.Title).Set("viewGroup", "episode")
	eps, paging := page(r, s.TV.Episodes(r.Context(), sh, se.Number))
	c.Attrs = append(c.Attrs, paging...)
	for _, m := range eps {
		c.Add(s.movieNode(r.Context(), m, false))
	}
	writeNode(w, r, c)
}

// allLeaves lists every episode of a show (or of a season).
func (s *Server) allLeaves(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	sh, se := s.tvItem(r.Context(), id)
	if sh == nil {
		http.NotFound(w, r)
		return
	}
	c := s.tvContainer(sh.Title).Set("viewGroup", "episode")
	var eps []*catalog.Movie
	for _, x := range sh.Seasons {
		if se == nil || x.Number == se.Number {
			eps = append(eps, s.TV.Episodes(r.Context(), sh, x.Number)...)
		}
	}
	items, paging := page(r, eps)
	c.Attrs = append(c.Attrs, paging...)
	for _, m := range items {
		c.Add(s.movieNode(r.Context(), m, false))
	}
	writeNode(w, r, c)
}

func (s *Server) tvSectionAll(w http.ResponseWriter, r *http.Request) {
	c := s.tvContainer("All Shows")
	var shows []*catalog.Show
	if s.TV != nil {
		shows = s.TV.AllShows(r.Context())
	}
	items, paging := page(r, shows)
	c.Attrs = append(c.Attrs, paging...)
	for _, sh := range items {
		c.Add(s.showNode(r.Context(), sh))
	}
	writeNode(w, r, c)
}

func (s *Server) tvRowHub(ctx context.Context, row, title, identifier string) *Node {
	if s.TV == nil {
		return nil
	}
	shows := s.TV.ShowRow(ctx, row)
	if len(shows) == 0 {
		return nil
	}
	hub := N("Hub", "Hub", A("hubKey", ""), A("key", "/hubs/home/tvrow/"+row), A("title", title),
		A("type", "show"), A("hubIdentifier", identifier), A("context", "hub."+identifier),
		A("size", len(shows)), A("more", false), A("style", "shelf"), A("promoted", true))
	for _, sh := range shows {
		hub.Add(s.showNode(ctx, sh))
	}
	return hub
}

func (s *Server) tvSectionHubs(w http.ResponseWriter, r *http.Request) {
	c := Container(A("allowSync", false), A("identifier", libraryProvider), A("librarySectionID", tvSectionID),
		A("librarySectionTitle", s.tvName()), A("librarySectionUUID", s.tvSectionUUID()))
	if s.LibraryRows != nil {
		for _, hub := range s.rowHubs(r, "tv") {
			c.Add(hub)
		}
		writeNode(w, r, c)
		return
	}
	c.Add(s.continueHubFor(r.Context(), "/library/sections/2/onDeck", "tv.inprogress", tvSectionID))
	if s.Watchlist != nil {
		if _, shows := s.Watchlist(r.Context(), token(r)); len(shows) > 0 {
			hub := N("Hub", "Hub", A("hubKey", ""), A("key", "/hubs/watchlist/shows"), A("title", "Your Watchlist"),
				A("type", "show"), A("hubIdentifier", "tv.watchlist"), A("context", "hub.tv.watchlist"),
				A("size", len(shows)), A("more", false), A("style", "shelf"), A("promoted", true))
			for _, sh := range shows {
				hub.Add(s.showNode(r.Context(), sh))
			}
			c.Add(hub)
		}
	}
	for _, tr := range tvRows {
		c.Add(s.tvRowHub(r.Context(), tr.row, tr.title, "tv."+tr.row))
	}
	writeNode(w, r, c)
}

func (s *Server) tvRowItems(w http.ResponseWriter, r *http.Request) {
	c := s.tvContainer(r.PathValue("row"))
	var shows []*catalog.Show
	if s.TV != nil {
		shows = s.TV.ShowRow(r.Context(), r.PathValue("row"))
	}
	items, paging := page(r, shows)
	c.Attrs = append(c.Attrs, paging...)
	for _, sh := range items {
		c.Add(s.showNode(r.Context(), sh))
	}
	writeNode(w, r, c)
}

// showSearchHub is the TV hub of /hubs/search.
func (s *Server) showSearchHub(ctx context.Context, q string) *Node {
	if s.TV == nil || strings.TrimSpace(q) == "" {
		return nil
	}
	hub := N("Hub", "Hub", A("title", "Shows"), A("type", "show"), A("hubIdentifier", "show"),
		A("context", ""), A("more", false), A("style", "shelf"))
	n := 0
	for _, sh := range s.TV.SearchShows(ctx, q) {
		hub.Add(s.showNode(ctx, sh))
		n++
	}
	return hub.Set("size", n)
}

// tvImageFor serves a show's or season's poster or backdrop.
func (s *Server) tvImageFor(w http.ResponseWriter, r *http.Request, sh *catalog.Show, se *catalog.Season, kind string) {
	holder := &catalog.Movie{PosterPath: sh.PosterPath, ArtPath: sh.ArtPath}
	if se != nil && se.Poster != "" {
		holder.PosterPath = se.Poster
	} else { // the show's poster, which a poster service may have
		holder.Show, holder.TMDBID, holder.IMDbID = sh, sh.TMDBID, sh.IMDbID
	}
	s.serveImage(w, r, holder, kind)
}

// watchlistShows is the "see all" list of the TV Shows watchlist row.
func (s *Server) watchlistShows(w http.ResponseWriter, r *http.Request) {
	c := s.tvContainer("Your Watchlist")
	if s.Watchlist != nil {
		_, shows := s.Watchlist(r.Context(), token(r))
		items, paging := page(r, shows)
		c.Attrs = append(c.Attrs, paging...)
		for _, sh := range items {
			c.Add(s.showNode(r.Context(), sh))
		}
	}
	writeNode(w, r, c)
}
