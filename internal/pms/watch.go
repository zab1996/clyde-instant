package pms

import (
	"context"
	"net/http"
	"strconv"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

type viewerKey struct{}

func withViewer(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, viewerKey{}, id)
}

// viewer is the plex.tv account a request is for (0 when unknown).
func viewer(ctx context.Context) int64 {
	id, _ := ctx.Value(viewerKey{}).(int64)
	return id
}

// ViewerID is the plex.tv account a request (context) is for, 0 when unknown.
func ViewerID(ctx context.Context) int64 { return viewer(ctx) }

// continueLimit caps the Continue Watching row.
const continueLimit = 20

// stateKey reads the item a state call is about (ratingKey= or key=).
func stateKey(r *http.Request) int {
	q := r.URL.Query()
	for _, k := range []string{"ratingKey", "key"} {
		if v := q.Get(k); v != "" {
			if m := metadataRef.FindStringSubmatch(v); m != nil {
				v = m[1]
			}
			if n, err := strconv.Atoi(v); err == nil {
				return n
			}
		}
	}
	return 0
}

// expand turns a show or season key into its episode keys; other keys
// stand for themselves.
func (s *Server) expand(ctx context.Context, key int) []int {
	sh, se := s.tvItem(ctx, key)
	if sh == nil {
		return []int{key}
	}
	var out []int
	for _, x := range sh.Seasons {
		if se == nil || x.Number == se.Number {
			for _, m := range s.TV.Episodes(ctx, sh, x.Number) {
				out = append(out, m.ID)
			}
		}
	}
	return out
}

func (s *Server) scrobble(w http.ResponseWriter, r *http.Request) {
	if key := stateKey(r); key != 0 && s.Watch != nil {
		keys := s.expand(r.Context(), key)
		s.Watch.Scrobble(viewer(r.Context()), keys...)
		if len(keys) == 1 && keys[0] == key {
			s.noteWatched(r, key, 0)
		}
	}
	writeNode(w, r, Container(A("size", 0)))
}

func (s *Server) unscrobble(w http.ResponseWriter, r *http.Request) {
	if key := stateKey(r); key != 0 && s.Watch != nil {
		s.Watch.Unscrobble(viewer(r.Context()), s.expand(r.Context(), key)...)
	}
	writeNode(w, r, Container(A("size", 0)))
}

// progress is the legacy /:/progress?key=&time=&state=.
func (s *Server) progress(w http.ResponseWriter, r *http.Request) {
	if key := stateKey(r); key != 0 && s.Watch != nil {
		t, _ := strconv.ParseInt(r.URL.Query().Get("time"), 10, 64)
		var dur, credits int64
		if m := s.item(r.Context(), key); m != nil && m.Info() != nil {
			dur, credits = m.Info().DurationMs, s.creditsStart(r.Context(), m)
		}
		if s.Watch.Progress(viewer(r.Context()), key, t, dur, credits, r.URL.Query().Get("state")) {
			s.noteWatched(r, key, t)
		}
	}
	writeNode(w, r, Container(A("size", 0)))
}

func (s *Server) removeFromContinue(w http.ResponseWriter, r *http.Request) {
	if key := stateKey(r); key != 0 && s.Watch != nil {
		s.Watch.ClearResume(viewer(r.Context()), key)
	}
	writeNode(w, r, Container(A("size", 0)))
}

// watchAttrs adds an item's resume point and watched state.
func (s *Server) watchAttrs(ctx context.Context, v *Node, m *catalog.Movie) {
	if s.Watch == nil {
		return
	}
	st := s.Watch.Get(viewer(ctx), m.ID)
	if st.OffsetMs > 0 {
		v.Set("viewOffset", st.OffsetMs)
	}
	if st.ViewCount > 0 {
		v.Set("viewCount", st.ViewCount)
	}
	if st.LastViewedAt > 0 {
		v.Set("lastViewedAt", st.LastViewedAt)
	}
}

// watchedLeaves counts watched episodes of a show (season < 0) or season.
func (s *Server) watchedLeaves(ctx context.Context, tmdbID, season int) int {
	if s.Watch == nil {
		return 0
	}
	n := 0
	for _, e := range s.Watch.RecentlyWatched(viewer(ctx)) {
		if kind, t, se, _ := catalog.ParseKey(e.Key); kind == catalog.KindEpisode && t == tmdbID && (season < 0 || se == season) {
			n++
		}
	}
	return n
}

// nextEpisode is the episode after m: the next in its season, else the
// first of the next season; nil at the end of the show.
func (s *Server) nextEpisode(ctx context.Context, m *catalog.Movie) *catalog.Movie {
	if !m.IsEpisode() || s.TV == nil {
		return nil
	}
	eps := s.TV.Episodes(ctx, m.Show, m.Season)
	for i, e := range eps {
		if e.Number == m.Number && i+1 < len(eps) {
			return eps[i+1]
		}
	}
	show := s.TV.Show(ctx, m.Show.TMDBID) // now: a new season may have started
	if show == nil {
		show = m.Show
	}
	for _, se := range show.Seasons {
		if se.Number > m.Season {
			if next := s.TV.Episodes(ctx, show, se.Number); len(next) > 0 {
				return next[0]
			}
		}
	}
	return nil
}

func (s *Server) unwatched(ctx context.Context, m *catalog.Movie) bool {
	return s.Watch == nil || s.Watch.Get(viewer(ctx), m.ID).ViewCount == 0
}

// continueItems is Continue Watching: titles with a resume point, newest
// first, then for each show the episode after the last one finished.
func (s *Server) continueItems(ctx context.Context) []*catalog.Movie {
	if s.Watch == nil {
		return nil
	}
	var out []*catalog.Movie
	shows := map[int]bool{} // one entry per show
	for _, e := range s.Watch.InProgress(viewer(ctx)) {
		if len(out) >= continueLimit {
			return out
		}
		m := s.item(ctx, e.Key)
		if m == nil {
			continue
		}
		if m.IsEpisode() {
			if shows[m.Show.TMDBID] {
				continue
			}
			shows[m.Show.TMDBID] = true
		}
		out = append(out, m)
	}
	for _, e := range s.Watch.RecentlyWatched(viewer(ctx)) {
		if len(out) >= continueLimit {
			break
		}
		if kind, tmdbID, _, _ := catalog.ParseKey(e.Key); kind != catalog.KindEpisode || shows[tmdbID] {
			continue
		}
		m := s.item(ctx, e.Key)
		if m == nil {
			continue
		}
		shows[m.Show.TMDBID] = true
		if next := s.nextEpisode(ctx, m); next != nil && s.unwatched(ctx, next) {
			out = append(out, next)
		}
	}
	return out
}

// showOnDeck is the episode a show's Play button plays: one in progress,
// else the one after the last watched, else the first.
func (s *Server) showOnDeck(ctx context.Context, sh *catalog.Show) *catalog.Movie {
	if s.Watch != nil {
		for _, e := range s.Watch.InProgress(viewer(ctx)) {
			if kind, t, _, _ := catalog.ParseKey(e.Key); kind == catalog.KindEpisode && t == sh.TMDBID {
				if m := s.item(ctx, e.Key); m != nil {
					return m
				}
			}
		}
		for _, e := range s.Watch.RecentlyWatched(viewer(ctx)) {
			if kind, t, _, _ := catalog.ParseKey(e.Key); kind == catalog.KindEpisode && t == sh.TMDBID {
				if m := s.item(ctx, e.Key); m != nil {
					if next := s.nextEpisode(ctx, m); next != nil {
						return next
					}
				}
				break
			}
		}
	}
	if len(sh.Seasons) > 0 {
		if eps := s.TV.Episodes(ctx, sh, sh.Seasons[0].Number); len(eps) > 0 {
			return eps[0]
		}
	}
	return nil
}

// continueOf keeps one section's part of Continue Watching: movies
// (section 1), episodes (section 2), or everything (0).
func (s *Server) continueOf(ctx context.Context, section int) []*catalog.Movie {
	all := s.continueItems(ctx)
	if section == 0 {
		return all
	}
	var out []*catalog.Movie
	for _, m := range all {
		if m.IsEpisode() == (section == tvSectionID) {
			out = append(out, m)
		}
	}
	return out
}

func (s *Server) continueHub(ctx context.Context, key, identifier string) *Node {
	return s.continueHubFor(ctx, key, identifier, 0)
}

// continueHubFor is the Continue Watching row, for Home (section 0) or one
// library section, as PMS puts it first in each section's hubs.
func (s *Server) continueHubFor(ctx context.Context, key, identifier string, section int) *Node {
	items := s.continueOf(ctx, section)
	kind, style := "mixed", "hero"
	switch section {
	case moviesSectionID:
		kind, style = "movie", "shelf"
	case tvSectionID:
		kind, style = "episode", "shelf"
	}
	hub := N("Hub", "Hub", A("key", key), A("title", "Continue Watching"), A("type", kind),
		A("hubIdentifier", identifier), A("context", "hub."+identifier), A("size", len(items)), A("more", false),
		A("style", style), A("promoted", true))
	for _, m := range items {
		hub.Add(s.movieNode(ctx, m, false))
	}
	return hub
}

// continueHubs answers /hubs/continueWatching as PMS does: a hub list with
// only the Continue Watching row.
func (s *Server) continueHubs(w http.ResponseWriter, r *http.Request) {
	c := Container(A("allowSync", false), A("identifier", libraryProvider))
	movies, shows := wantsSection(r, moviesSectionID), wantsSection(r, tvSectionID)
	switch {
	case movies && shows:
		c.Add(s.continueHub(r.Context(), "/hubs/home/continueWatching", "home.continue"))
	case movies:
		c.Add(s.continueHubFor(r.Context(), "/hubs/sections/1/continueWatching/items", "home.continue", moviesSectionID))
	case shows:
		c.Add(s.continueHubFor(r.Context(), "/hubs/sections/2/continueWatching/items", "home.continue", tvSectionID))
	}
	writeNode(w, r, c)
}

// continueList serves /hubs/home/continueWatching, /hubs/home/onDeck and
// /library/onDeck: the row's items.
func (s *Server) continueList(w http.ResponseWriter, r *http.Request) {
	section, _ := strconv.Atoi(r.PathValue("id"))
	items, paging := page(r, s.continueOf(r.Context(), section))
	c := Container(A("allowSync", false), A("identifier", libraryProvider), A("mediaTagPrefix", mediaTagPrefix),
		A("mediaTagVersion", mediaTagVersion))
	c.Attrs = append(c.Attrs, paging...)
	for _, m := range items {
		c.Add(s.movieNode(r.Context(), m, false))
	}
	writeNode(w, r, c)
}

// related answers /library/metadata/{id}/related: no recommendations yet.
func (s *Server) related(w http.ResponseWriter, r *http.Request) {
	writeNode(w, r, Container(A("size", 0)))
}
