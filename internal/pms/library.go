package pms

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
)

const (
	moviesSectionID  = 1
	libraryProvider  = "com.plexapp.plugins.library"
	mediaTagPrefix   = "/system/bundle/media/flags/"
	mediaTagVersion  = 1792751798
	moviesSectionKey = "/library/sections/1"
)

func (s *Server) sectionDirectory() *Node {
	return N("Directory", "Directory",
		A("allowSync", false), A("art", "/:/resources/movie-fanart.jpg"), A("composite", ""),
		A("filters", true), A("refreshing", false), A("thumb", "/:/resources/movie.png"),
		A("key", strconv.Itoa(moviesSectionID)), A("type", "movie"), A("title", "Movies"),
		A("agent", "tv.plex.agents.movie"), A("scanner", "Plex Movie"), A("language", "en-US"),
		A("uuid", s.sectionUUID()), A("updatedAt", s.latestAdded()), A("createdAt", s.latestAdded()),
		A("scannedAt", s.latestAdded()), A("content", true), A("directory", true),
		A("contentChangedAt", s.latestAdded()), A("hidden", 0))
}

func (s *Server) sections(w http.ResponseWriter, r *http.Request) {
	c := Container(A("allowSync", false), A("title1", "Plex Library")).Add(s.sectionDirectory())
	if s.TV != nil {
		c.Add(s.tvSectionDirectory())
	}
	writeNode(w, r, c)
}

func (s *Server) section(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") == strconv.Itoa(tvSectionID) && s.TV != nil {
		c := s.tvContainer("").Set("content", "secondary").Set("viewGroup", "secondary")
		c.Add(N("Directory", "Directory", A("key", "all"), A("title", "All Shows")))
		writeNode(w, r, c)
		return
	}
	if r.PathValue("id") != strconv.Itoa(moviesSectionID) {
		http.NotFound(w, r)
		return
	}
	c := Container(A("allowSync", false), A("art", "/:/resources/movie-fanart.jpg"), A("content", "secondary"),
		A("identifier", libraryProvider), A("librarySectionID", moviesSectionID), A("mediaTagPrefix", mediaTagPrefix),
		A("mediaTagVersion", mediaTagVersion), A("thumb", "/:/resources/movie.png"), A("title1", "Movies"),
		A("viewGroup", "secondary"), A("viewMode", 65592))
	c.Add(N("Directory", "Directory", A("key", "all"), A("title", "All Movies")))
	writeNode(w, r, c)
}

func (s *Server) sectionContainer(title2 string) *Node {
	return Container(A("allowSync", false), A("art", "/:/resources/movie-fanart.jpg"),
		A("identifier", libraryProvider), A("librarySectionID", moviesSectionID),
		A("librarySectionTitle", "Movies"), A("librarySectionUUID", s.sectionUUID()),
		A("mediaTagPrefix", mediaTagPrefix), A("mediaTagVersion", mediaTagVersion),
		A("thumb", "/:/resources/movie.png"), A("title1", "Movies"), A("title2", title2),
		A("viewGroup", "movie"), A("viewMode", 65592))
}

func (s *Server) sectionAll(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") == strconv.Itoa(tvSectionID) && s.TV != nil {
		s.tvSectionAll(w, r)
		return
	}
	if r.PathValue("id") != strconv.Itoa(moviesSectionID) {
		http.NotFound(w, r)
		return
	}
	c := s.sectionContainer("All Movies")
	movies, paging := page(r, s.Catalog.All(r.Context()))
	c.Attrs = append(c.Attrs, paging...)
	for _, m := range movies {
		c.Add(s.movieNode(r.Context(), m, false))
	}
	writeNode(w, r, c)
}

func (s *Server) movieByPath(w http.ResponseWriter, r *http.Request) *catalog.Movie {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return nil
	}
	m := s.item(r.Context(), id)
	if m == nil {
		http.NotFound(w, r)
	}
	return m
}

func (s *Server) metadata(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	if sh, se := s.tvItem(r.Context(), id); sh != nil {
		s.tvMetadata(w, r, sh, se)
		return
	}
	m := s.movieByPath(w, r)
	if m == nil {
		return
	}
	// The details (summary, cast) are answered at once; the release is got
	// ready meanwhile, so Play, which waits for it, usually finds it done. A
	// request while it is being got ready waits for it (Plezy asks again at
	// Play and plays what it gets): then it has the real tracks and subtitles.
	subCtx := r.Context()
	if s.needsResolve(r, m) {
		done, running := s.prepare(r, m)
		wait := prepareWait
		if !running {
			// A new one: apps get a few seconds of it, as Ether gives them,
			// so the first answer usually has the real file (codec, HDR,
			// tracks) they choose direct play and their decoder from.
			// Browsers show the page at once.
			wait = 0
			if ClientClass(r.Context()) != compat.Browser {
				wait = appDetailsWait
				// The subtitle search that follows gets what is left of
				// the same allowance, not a wait of its own.
				var cancel context.CancelFunc
				subCtx, cancel = context.WithTimeout(r.Context(), appDetailsWait)
				defer cancel()
			}
		}
		if wait > 0 {
			select {
			case <-done:
			case <-time.After(wait):
			case <-r.Context().Done():
			}
		}
	}
	if s.SubtitlesSearched != nil && m.StreamURL() != "" {
		// What the subtitle search finds is listed (pending until Play):
		// Plezy loads the listed subtitles at Play from this answer.
		s.SubtitlesSearched(subCtx, m)
	}
	writeNode(w, r, s.itemContainer(m).Add(s.withMarkers(r, s.movieNode(r.Context(), m, true), m)))
}

// prepareWait bounds how long a details request waits for a release being got
// ready by an earlier one; appDetailsWait how long an app's request that
// started it does.
const prepareWait = 20 * time.Second

var appDetailsWait = 4 * time.Second // a var for tests

// prepare resolves m in the background for the viewer and kind of client of
// r, once at a time per title, Version view and kind of client: two viewers
// with different Versions each get theirs ready. It returns the channel of
// channel closed when it is done, and whether it was already running.
func (s *Server) prepare(r *http.Request, m *catalog.Movie) (done <-chan struct{}, running bool) {
	key := strconv.Itoa(m.ID) + "|" + s.tagOf(r.Context(), m) + "|" + string(ClientClass(r.Context()))
	s.mu.Lock()
	if s.preparing == nil {
		s.preparing = map[string]chan struct{}{}
	}
	if ch, ok := s.preparing[key]; ok {
		s.mu.Unlock()
		return ch, true
	}
	ch := make(chan struct{})
	s.preparing[key] = ch
	s.mu.Unlock()
	ctx := context.WithoutCancel(r.Context()) // the details answer does not wait for it
	s.prepWG.Add(1)
	go func() {
		defer s.prepWG.Done()
		defer func() {
			s.mu.Lock()
			delete(s.preparing, key)
			s.mu.Unlock()
			close(ch)
		}()
		if err := s.Resolve(ctx, m); err != nil {
			slog.Warn("getting the release ready failed; Play tries again", "movie", m.Title, "err", err)
		}
	}()
	return ch, false
}

// WaitPrepared waits for the releases being got ready after details were
// opened (tests, and anything that must see their outcome).
func (s *Server) WaitPrepared() { s.prepWG.Wait() }
