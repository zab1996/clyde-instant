package pms

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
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
		A("key", strconv.Itoa(moviesSectionID)), A("type", "movie"), A("title", s.moviesName()),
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
		A("mediaTagVersion", mediaTagVersion), A("thumb", "/:/resources/movie.png"), A("title1", s.moviesName()),
		A("viewGroup", "secondary"), A("viewMode", 65592))
	c.Add(N("Directory", "Directory", A("key", "all"), A("title", "All Movies")))
	writeNode(w, r, c)
}

func (s *Server) sectionContainer(title2 string) *Node {
	return Container(A("allowSync", false), A("art", "/:/resources/movie-fanart.jpg"),
		A("identifier", libraryProvider), A("librarySectionID", moviesSectionID),
		A("librarySectionTitle", s.moviesName()), A("librarySectionUUID", s.sectionUUID()),
		A("mediaTagPrefix", mediaTagPrefix), A("mediaTagVersion", mediaTagVersion),
		A("thumb", "/:/resources/movie.png"), A("title1", s.moviesName()), A("title2", title2),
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
	// The details (summary, cast) are answered at once, saying nothing of the
	// file until its release is got ready; the app is then told the title
	// changed (tellReady) and asks again. A request while it is being got
	// ready waits for it (Plezy asks again at Play and plays what it gets):
	// then it has the real tracks and subtitles.
	ready := true
	if s.needsResolve(r, m) {
		done, running := s.prepare(r, m)
		if running {
			t := time.NewTimer(prepareWait)
			defer t.Stop()
			select {
			case <-done:
			case <-t.C:
			case <-r.Context().Done():
			}
		}
		select {
		case <-done:
		default:
			ready = false
			go s.tellReady(r, m, done, time.After(readyNoticeAfter))
		}
	}
	if ready && s.SubtitlesSearched != nil && m.StreamURL() != "" {
		// What the subtitle search finds is listed (pending until Play):
		// Plezy loads the listed subtitles at Play from this answer.
		s.SubtitlesSearched(r.Context(), m)
	}
	v := s.movieNode(r.Context(), m, true)
	if !ready && s.Outdated != nil && s.Outdated(m) {
		// An earlier release is known, but another is being picked (the
		// Versions changed): an app would play by the old one's tracks.
		for i, ch := range v.Children {
			if ch.Tag == "Media" {
				v.Children[i] = blankMedia(m, s.tagOf(r.Context(), m), catalog.Placeholder(m.Runtime))
			}
		}
	}
	writeNode(w, r, s.itemContainer(m).Add(s.withMarkers(r, v, m)))
}

// prepareWait bounds how long a details request waits for a release being got
// ready by an earlier one.
const prepareWait = 20 * time.Second

// readyNoticeAfter is the least time between a details answer without the file
// and the notice that it is ready: an app must have shown the page to refresh it.
var readyNoticeAfter = time.Second // a var for tests

// tellReady tells the viewer's apps that m changed once its release is ready,
// so an open details page asks again and shows the real file. Nothing is said
// when none was found, nor before shown.
func (s *Server) tellReady(r *http.Request, m *catalog.Movie, done <-chan struct{}, shown <-chan time.Time) {
	<-done
	<-shown
	if m.StreamURL() != "" && !s.needsResolve(r, m) {
		s.notifier.send(s.changedNotice(viewer(r.Context()), m))
	}
}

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
