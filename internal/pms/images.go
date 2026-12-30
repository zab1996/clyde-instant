package pms

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

func (s *Server) imageURL(m *catalog.Movie, kind string) string {
	if m.Show != nil { // an episode's still is never a service's poster
		return fmt.Sprintf("/library/metadata/%d/%s/%d", m.ID, kind, m.AddedAt)
	}
	return s.tvImage(m.ID, kind, m.AddedAt)
}

// tvImage is the address of a show's or season's picture.
func (s *Server) tvImage(id int, kind string, ts int64) string {
	if kind == "thumb" && s.PosterStamp != nil {
		ts += s.PosterStamp()
	}
	return fmt.Sprintf("/library/metadata/%d/%s/%d", id, kind, ts)
}

func hasImage(m *catalog.Movie, kind string) bool {
	if kind == "art" {
		return m.Art != "" || m.ArtPath != ""
	}
	return m.Poster != "" || m.PosterPath != ""
}

func (s *Server) metadataImage(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	if sh, se := s.tvItem(r.Context(), id); sh != nil {
		s.tvImageFor(w, r, sh, se, r.PathValue("kind"))
		return
	}
	m := s.movieByPath(w, r)
	if m == nil {
		return
	}
	s.serveImage(w, r, m, r.PathValue("kind"))
}

func (s *Server) serveImage(w http.ResponseWriter, r *http.Request, m *catalog.Movie, kind string) {
	path := m.Poster
	if kind == "art" {
		path = m.Art
	}
	w.Header().Set("Cache-Control", "max-age=86400")
	if path != "" {
		http.ServeFile(w, r, path)
		return
	}
	if s.Images != nil {
		if b, ctype, err := s.Images(r.Context(), m, kind); err == nil {
			w.Header().Set("Content-Type", ctype)
			_, _ = w.Write(b)
			return
		}
	}
	http.NotFound(w, r)
}

// plexAvatar is a Plex account's picture.
var plexAvatar = regexp.MustCompile(`^https://plex\.tv/users/[0-9a-zA-Z]+/avatar(\?[0-9a-z=&]*)?$`)

// photoTranscode serves the original image; resizing comes later. Account
// pictures are on plex.tv, and only those are sent elsewhere.
func (s *Server) photoTranscode(w http.ResponseWriter, r *http.Request) {
	u := r.URL.Query().Get("url")
	if plexAvatar.MatchString(u) || strings.HasPrefix(u, "https://image.tmdb.org/t/p/") {
		// Pictures already on a public image server (Plex avatars; TMDB, which apps like
		// Plezy hand back here to be resized): the app loads them from there.
		w.Header().Set("Cache-Control", "max-age=86400")
		http.Redirect(w, r, u, http.StatusFound)
		return
	}
	if i := strings.Index(u, "/library/metadata/"); i >= 0 {
		parts := strings.Split(strings.Trim(u[i+len("/library/metadata/"):], "/"), "/")
		if len(parts) >= 2 {
			if id, err := strconv.Atoi(parts[0]); err == nil {
				if sh, se := s.tvItem(r.Context(), id); sh != nil {
					s.tvImageFor(w, r, sh, se, parts[1])
					return
				}
				if m := s.item(r.Context(), id); m != nil {
					s.serveImage(w, r, m, parts[1])
					return
				}
			}
		}
	}
	http.NotFound(w, r)
}
