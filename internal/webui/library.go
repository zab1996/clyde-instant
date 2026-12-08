package webui

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/library"
	"github.com/zab1996/clyde-instant/internal/resolve"
)

func firstN(rs []resolve.Record, n int) []resolve.Record {
	if len(rs) > n {
		return rs[:n]
	}
	return rs
}

type movieCard struct {
	Movie          *catalog.Movie
	Pinned, Hidden bool
}

func (s *Server) libraryPage(w http.ResponseWriter, r *http.Request) {
	lib := s.App.Library()
	data := map[string]any{"Query": r.URL.Query().Get("q"), "HasLibrary": lib != nil}
	if lib != nil {
		ctx := r.Context()
		cards := func(ms []*catalog.Movie) []movieCard {
			var out []movieCard
			for _, m := range ms {
				out = append(out, movieCard{m, lib.IsPinned(m.TMDBID), lib.IsHidden(m.TMDBID)})
			}
			return out
		}
		if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
			data["Results"] = cards(lib.Search(ctx, q))
		}
		pinned, hidden := lib.State()
		data["Sources"] = lib.SourceNames()
		if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
			data["ShowResults"] = lib.SearchShows(ctx, q)
		}
		if data["Query"] == "" {
			// Every row at once; each is cached afterwards.
			var mu sync.Mutex
			var wg sync.WaitGroup
			put := func(key string, f func() any) {
				wg.Add(1)
				go func() {
					defer wg.Done()
					v := f()
					mu.Lock()
					data[key] = v
					mu.Unlock()
				}()
			}
			put("Pinned", func() any { return cards(lib.Movies(ctx, pinned)) })
			put("MyList", func() any { return cards(lib.Row(ctx, "mylist")) })
			put("Hidden", func() any { return cards(lib.Movies(ctx, hidden)) })
			put("TrendingMovies", func() any { return cards(firstMovies(lib.Row(ctx, "trending"), 20)) })
			put("PopularMovies", func() any { return cards(firstMovies(lib.Row(ctx, "popular"), 20)) })
			put("TrendingShows", func() any { return firstShows(lib.ShowRow(ctx, "trending"), 20) })
			put("PopularShows", func() any { return firstShows(lib.ShowRow(ctx, "popular"), 20) })
			wg.Wait()
		}
	}
	s.render(w, r, "library", data)
}

func firstMovies(m []*catalog.Movie, n int) []*catalog.Movie {
	if len(m) > n {
		return m[:n]
	}
	return m
}

func firstShows(s []*catalog.Show, n int) []*catalog.Show {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// showPage lists a show's seasons and one season's episodes, each with
// Resolve (pick a release now and show why).
func (s *Server) showPage(w http.ResponseWriter, r *http.Request) {
	lib := s.App.Library()
	id, _ := strconv.Atoi(r.PathValue("tmdb"))
	if lib == nil || id == 0 {
		http.NotFound(w, r)
		return
	}
	sh := lib.Show(r.Context(), id)
	if sh == nil {
		back(w, r, prefix+"/library", "TMDB has no such show")
		return
	}
	season := 0
	if n, err := strconv.Atoi(r.URL.Query().Get("season")); err == nil {
		season = n
	}
	if sh.Season(season) == nil && len(sh.Seasons) > 0 {
		season = sh.Seasons[0].Number
	}
	var eps []*catalog.Movie
	if season > 0 {
		eps = lib.Episodes(r.Context(), sh, season)
	}
	s.render(w, r, "show", map[string]any{"Show": sh, "Season": season, "Episodes": eps})
}

func (s *Server) libraryAction(w http.ResponseWriter, r *http.Request) {
	lib := s.App.Library()
	id, _ := strconv.Atoi(r.FormValue("tmdb"))
	ret := r.FormValue("return")
	if !strings.HasPrefix(ret, prefix+"/") {
		ret = prefix + "/library"
	}
	if lib == nil || id == 0 {
		back(w, r, ret, "Nothing to change")
		return
	}
	// The library page toggles pins and hides in place and wants JSON back.
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		switch r.FormValue("action") {
		case "pin", "unpin":
			lib.Pin(id, r.FormValue("action") == "pin")
		case "hide", "unhide":
			lib.Hide(id, r.FormValue("action") == "hide")
		default:
			http.Error(w, "unknown action", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"pinned":%t,"hidden":%t}`, lib.IsPinned(id), lib.IsHidden(id))
		return
	}
	switch r.FormValue("action") {
	case "pin":
		lib.Pin(id, true)
		back(w, r, ret, "Added to the library")
	case "unpin":
		lib.Pin(id, false)
		back(w, r, ret, "Removed from the library")
	case "hide":
		lib.Hide(id, true)
		back(w, r, ret, "Hidden from rows and search")
	case "unhide":
		lib.Hide(id, false)
		back(w, r, ret, "Shown again")
	case "resolve", "resolve_episode":
		m := lib.Get(r.Context(), library.RemoteBase+id)
		if r.FormValue("action") == "resolve_episode" {
			m = lib.Get(r.Context(), id) // id is the episode's ratingKey
		}
		if m == nil {
			back(w, r, ret, "TMDB has no such title")
			return
		}
		name := m.DisplayTitle()
		err := s.App.Resolve(r.Context(), m)
		if recs := s.App.Records(); len(recs) > 0 && recs[0].Movie == name {
			http.Redirect(w, r, fmt.Sprintf("%s/log/%d", prefix, recs[0].ID), http.StatusSeeOther)
			return
		}
		msg := "Resolved"
		if err != nil {
			msg = "Resolve failed: " + err.Error()
		}
		back(w, r, ret, msg)
	default:
		back(w, r, ret, "Unknown action")
	}
}
