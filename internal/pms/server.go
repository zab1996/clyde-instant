package pms

import (
	"context"
	"crypto/sha1"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/markers"
	"github.com/zab1996/clyde-instant/internal/plextv"
	"github.com/zab1996/clyde-instant/internal/stream"
	"github.com/zab1996/clyde-instant/internal/watch"
)

// Version is the PMS protocol version Clyde Instant reports. Clients gate features
// on it, so it tracks the real PMS release the fixtures were recorded from.
const Version = "1.43.5.11079-clydeinstant"

// Library is what the server browses: a fixed catalogue, or the whole TMDB
// catalogue with movies created on first use.
type Library interface {
	Get(ctx context.Context, id int) *catalog.Movie
	All(ctx context.Context) []*catalog.Movie
	// Row returns a home row: "recent", "trending", "popular", "mylist".
	Row(ctx context.Context, name string) []*catalog.Movie
	Search(ctx context.Context, query string) []*catalog.Movie
}

// Authorizer reports whether a client token may use this server.
type Authorizer func(ctx context.Context, token string) (bool, error)

type Server struct {
	MachineID    string
	FriendlyName string
	OwnerName    string
	// OwnerSubscription is the owner's Plex Pass and its features, which a
	// real server shows the apps (myPlexSubscription, ownerFeatures). Without
	// it friends away from home are asked for a Remote Watch Pass. Optional.
	OwnerSubscription func() (active bool, features []string)

	Catalog Library
	TV      TVLibrary    // optional
	Watch   *watch.Store // resume points and watched state (optional)
	Streams *stream.Manager
	HLS     *stream.HLS

	// Resolve finds a stream for a remote movie and records it on the movie
	// (catalog.Movie.SetStream). Images serves remote artwork.
	Resolve func(ctx context.Context, m *catalog.Movie) error
	// PlayStarting runs when a resolved title starts (Play was pressed, or
	// the client went on to the next episode): subtitles are fetched here. It may wait briefly so
	// the answer already lists them.
	PlayStarting func(ctx context.Context, m *catalog.Movie)
	// FetchSubtitles downloads the pending subtitles of m and waits for them
	// (a player asked for one's file). Optional.
	FetchSubtitles func(ctx context.Context, m *catalog.Movie)
	// FetchSubtitleLanguage downloads a subtitle in one language (two-letter
	// code) for m, even one the file carries, adds it to m's subtitles and
	// reports whether m has one in that language now. Optional.
	FetchSubtitleLanguage func(ctx context.Context, m *catalog.Movie, lang string) bool
	// SearchSubtitles is Plex's subtitle search for m in one language;
	// PickSubtitle downloads a result and adds it to m's subtitles.
	// Optional: without them the search finds nothing.
	SearchSubtitles func(ctx context.Context, m *catalog.Movie, lang string) []SubtitleOffer
	PickSubtitle    func(ctx context.Context, m *catalog.Movie, id string) error
	// UploadSubtitle saves a subtitle file the owner uploaded for m in a
	// language; DeleteSubtitle removes a saved one (its Sidecar.Path).
	// Both update m's subtitles. Optional.
	UploadSubtitle func(ctx context.Context, m *catalog.Movie, lang, name string, data []byte) error
	DeleteSubtitle func(ctx context.Context, m *catalog.Movie, path string) error
	// ExtractSubtitle reads one of a file's own text subtitles out as SRT;
	// nil uses ffmpeg (stream.ExtractSubtitle). Set by tests.
	ExtractSubtitle func(ctx context.Context, file string, index int) ([]byte, error)
	// SubtitlesSearched waits briefly for the subtitle search that follows
	// getting m's release, so a details answer lists what it found. Optional.
	SubtitlesSearched func(ctx context.Context, m *catalog.Movie)
	// SubtitleOn is the subtitle language to turn on for a viewer hearing
	// audio (a language code, "" unknown), or "" for none, per the subtitle
	// settings. Optional.
	SubtitleOn func(ctx context.Context, audio string) string
	// ForcedSubtitles reports whether the file's own forced subtitle track
	// in the audio's language is turned on when no subtitles are (the
	// subtitle settings do not say never). Optional.
	ForcedSubtitles func() bool
	// SubtitleLanguages are the languages the subtitle settings want. The
	// file's own subtitle tracks in other languages are not listed (MULTi
	// releases carry twenty or more). Optional: nil lists them all.
	SubtitleLanguages func() []string
	// Watchlist is the viewer's own Plex watchlist (by the token their app
	// sends), for the "Your Watchlist" rows of Movies and TV Shows.
	Watchlist func(ctx context.Context, token string) ([]*catalog.Movie, []*catalog.Show)
	// LibraryNames are the owner's names for the two libraries; "" keeps
	// "Movies" or "TV Shows". Only the name changes, never the key or uuid
	// that shares and pinned libraries go by. Optional.
	LibraryNames func() (movies, tv string)
	// LibraryRows are a library's rows ("movies" or "tv") for the viewer
	// with this token, in order; nil keeps the built-in rows.
	LibraryRows func(ctx context.Context, section, token string) []LibraryRow
	// HomeRows are the library's rows that are on Home, also those switched
	// off in the library itself; nil keeps the built-in Home.
	HomeRows func(ctx context.Context, section, token string) []LibraryRow
	Images   func(ctx context.Context, m *catalog.Movie, kind string) ([]byte, string, error)
	// PosterStamp changes when movie and show posters do, so that apps, which
	// keep a picture by its address, fetch them again (optional).
	PosterStamp func() int64
	// Outdated reports a movie whose release was picked before the owner
	// changed the Versions, so it is picked again (optional).
	Outdated func(m *catalog.Movie) bool
	// Refresh replaces a remote movie's failing link with a fresh one for
	// the same file (same release, same size); optional.
	Refresh func(ctx context.Context, m *catalog.Movie) error
	// Markers returns skip ranges for a resolved movie (optional).
	Markers   func(ctx context.Context, m *catalog.Movie) []markers.Marker
	Authorize Authorizer
	// Viewer maps an authorised token to its plex.tv account id, whose
	// watch history requests use (optional).
	Viewer func(ctx context.Context, token string) int64
	// ShareFilters are the limits the owner set in Plex on a friend's share
	// (movies, TV), e.g. "contentRating<=PG-13"; optional.
	ShareFilters func(ctx context.Context, viewer int64) (movies, tv string)
	// DirectPlayOnly, when it reports true, refuses every conversion,
	// even a copy remux.
	DirectPlayOnly func() bool
	// VideoEncoder names the encoder conversions use: "cpu" (default),
	// "nvidia" or "vaapi".
	VideoEncoder func() string
	// ConvertBrowserAudio, when it reports true, lets browsers have sound
	// they cannot decode converted to AAC, also with DirectPlayOnly.
	ConvertBrowserAudio func() bool
	// AudioLanguage is the language the viewer wants (their Version's);
	// optional.
	AudioLanguage func(ctx context.Context) string

	// VersionFor is the Version the viewer of a request has; optional.
	VersionFor func(ctx context.Context) string

	// Account names a plex.tv account and tells whether it owns the server
	// (Dashboard Now Playing; who may see others' sessions). Optional.
	Account func(ctx context.Context, id int64) Account
	// Webhooks are the addresses the owner set on plex.tv (Account >
	// Webhooks), called for plays by SendWebhooks. fresh asks for a recent
	// list rather than one known for a while. Optional.
	Webhooks func(ctx context.Context, fresh bool) ([]string, error)

	vmu        sync.Mutex
	views      map[viewKey]*view
	swapMisses map[viewKey]time.Time // fits that found no release lately

	mu         sync.Mutex
	playQueues map[int]*playQueue
	nextPQ     int
	prepared   recent                   // episodes whose next one was got ready
	preparing  map[string]chan struct{} // titles being got ready after their details were opened; closed when done
	prepWG     sync.WaitGroup           // those, for tests to wait on
	subChoices map[choiceKey]trackPick
	audChoices map[choiceKey]trackPick
	started    recent                         // titles PlayStarting ran for
	playLogged recent                         // plays described in the log (playlog.go)
	matroska   map[string]*matroskaRun        // running protocol=http streams by session (matroska.go)
	embSubs    map[embSubKey]*embSubJob       // the file's own subtitles read out (embeddedSubFile)
	langFetch  map[langFetchKey]chan struct{} // subtitle downloads for one language (startLanguage)
	langMiss   map[langFetchKey]time.Time     // languages no provider had, when
	offers     map[int]offerRef               // subtitle search results listed (subsearch.go)
	offerSeq   int
	subPicks   map[choiceKey]chan struct{} // picked search results downloading
	hlsSubs    map[string]hlsSub           // HLS subtitle renditions by session (hlssubs.go)

	credits map[int]creditsTime // where titles' credits start (credits.go)

	sessions sessions
	notifier notifier
	plays    plays             // what was played lately (plays.go)
	webhooks chan webhookEvent // waiting for SendWebhooks
}

func (s *Server) directPlayOnly() bool { return s.DirectPlayOnly != nil && s.DirectPlayOnly() }

func (s *Server) convertBrowserAudio() bool {
	return s.ConvertBrowserAudio != nil && s.ConvertBrowserAudio()
}

// SetIdentity changes the name and owner shown to clients (settings, claim).
func (s *Server) SetIdentity(name, owner string) {
	s.mu.Lock()
	s.FriendlyName, s.OwnerName = name, owner
	s.mu.Unlock()
}

func (s *Server) ownerSubscription() (bool, string) {
	if s.OwnerSubscription == nil {
		return false, ""
	}
	active, features := s.OwnerSubscription()
	if !active {
		return false, ""
	}
	return true, strings.Join(features, ",")
}

func (s *Server) identityNames() (name, owner string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.FriendlyName, s.OwnerName
}

// Sessions lists what clients are playing now.
func (s *Server) Sessions() []Session { return s.sessions.list() }

// moviesName and tvName are the libraries' names in Plex apps.
func (s *Server) moviesName() string {
	if s.LibraryNames != nil {
		if movies, _ := s.LibraryNames(); movies != "" {
			return movies
		}
	}
	return "Movies"
}

func (s *Server) tvName() string {
	if s.LibraryNames != nil {
		if _, tv := s.LibraryNames(); tv != "" {
			return tv
		}
	}
	return "TV Shows"
}

func (s *Server) sectionUUID() string   { return s.libraryUUID("movies") }
func (s *Server) tvSectionUUID() string { return s.libraryUUID("tv") }

// Sections are the libraries, as registered with plex.tv (key, type, title,
// uuid), so the owner can share them.
func (s *Server) Sections() []plextv.Section {
	out := []plextv.Section{{Key: moviesSectionID, Type: "movie", Title: s.moviesName(), UUID: s.sectionUUID()}}
	if s.TV != nil {
		out = append(out, plextv.Section{Key: tvSectionID, Type: "show", Title: s.tvName(), UUID: s.tvSectionUUID()})
	}
	return out
}

// libraryUUID is a library's fixed id, derived from the server's.
func (s *Server) libraryUUID(name string) string {
	h := fmt.Sprintf("%x", sha1.Sum([]byte(s.MachineID+"/"+name)))
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	get := func(pattern string, h http.HandlerFunc) { mux.HandleFunc("GET "+pattern, h) }
	s.sessions.changed = s.sessionChanged
	s.webhooks = make(chan webhookEvent, webhookQueue)
	s.sessions.ended = s.endTranscodes

	get("/status/sessions", s.statusSessions)
	get("/:/websockets/notifications", s.websocketNotifications)
	get("/:/eventsource/notifications", s.eventsourceNotifications)

	get("/identity", s.identity)
	get("/{$}", s.root)
	get("/myplex/account", s.myPlexAccount)
	get("/media/providers", s.providers)
	get("/library/sections", s.sections)
	get("/library/sections/{id}", s.section)
	get("/library/sections/{id}/all", s.sectionAll)
	get("/library/sections/{id}/contentRating", s.contentRatings)
	get("/library/metadata/{id}", s.metadata)
	get("/library/metadata/{id}/{kind}/{ts}", s.metadataImage)
	get("/library/metadata/{id}/children", s.children)
	get("/library/metadata/{id}/related", s.related)
	get("/hubs/metadata/{id}/related", s.related)   // the path newer apps (Plezy) ask
	get("/library/metadata/{id}/extras", s.related) // no trailers or extras: an empty list
	get("/hubs/continueWatching", s.continueHubs)   // the provider's continuewatching feature
	get("/hubs/home/continueWatching", s.continueList)
	get("/hubs/home/onDeck", s.continueList)
	get("/library/onDeck", s.continueList)
	get("/library/sections/{id}/onDeck", s.continueList)
	get("/:/scrobble", s.scrobble)
	get("/:/unscrobble", s.unscrobble)
	get("/:/progress", s.progress)
	mux.HandleFunc("PUT /actions/removeFromContinueWatching", s.removeFromContinue)
	get("/library/metadata/{id}/allLeaves", s.allLeaves)
	get("/library/metadata/{id}/subtitles", s.subtitleSearch)
	mux.HandleFunc("PUT /library/metadata/{id}/subtitles", s.subtitlePick)
	mux.HandleFunc("POST /library/metadata/{id}/subtitles", s.subtitleUpload)
	mux.HandleFunc("DELETE /library/streams/{id}", s.deleteSubtitle)
	get("/hubs/home/tvrow/{row}", s.tvRowItems)
	get("/photo/:/transcode", s.photoTranscode)
	get("/library/parts/{id}/{ts}/{file}", s.partFile)
	get("/library/streams/{id}", s.sidecarFile)
	// Apps PUT a stream's settings (offset, forced); PMS accepts them
	// without changing the track, as Ether does. A 404 showed an error.
	mux.HandleFunc("PUT /library/streams/{id}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	get("/subtitles/:/transcode/universal/start", s.subtitleScript)
	get("/video/:/transcode/universal/subtitles", s.subtitleScript)
	mux.HandleFunc("PUT /library/parts/{id}", s.selectStreams)
	get("/hubs", s.homeHubs)
	get("/hubs/promoted", s.homeHubs) // Home in Plex's own apps, one request per pinned library
	get("/hubs/popularInLibraries", s.emptyList)
	get("/hubs/sections/{id}/continueWatching/items", s.continueList)
	get("/hubs/sections/{id}", s.sectionHubs)
	get("/hubs/home/recentlyAdded", s.recentlyAddedHub)
	get("/hubs/home/row/{row}", s.rowItems)
	get("/hubs/watchlist/movies", s.watchlistMovies)
	get("/hubs/rows/{section}/{id}", s.libraryRowItems)
	get("/hubs/watchlist/shows", s.watchlistShows)
	get("/hubs/search", s.search)
	get("/library/search", s.librarySearch)
	get("/library/sections/{id}/sorts", s.emptyList)
	get("/library/sections/{id}/filters", s.emptyList)
	get("/library/recentlyAdded", s.recentlyAdded)

	mux.HandleFunc("POST /playQueues", s.createPlayQueue)
	get("/playQueues/{id}", s.getPlayQueue)
	get("/:/timeline", s.timeline)
	mux.HandleFunc("POST /:/timeline", s.timeline) // Plezy reports progress with POST

	get("/video/:/transcode/universal/decision", s.decision)
	get("/video/:/transcode/universal/start.mpd", s.startMPD)
	get("/video/:/transcode/universal/start.m3u8", s.startM3U8)
	get("/video/:/transcode/universal/start", s.startMatroska)
	get("/video/:/transcode/universal/start.mkv", s.startMatroska) // Plex for Roku's name for it
	get("/video/:/transcode/universal/session/{session}/{rep}/{seg}", s.segment)
	get("/video/:/transcode/universal/stop", s.stopTranscode)
	get("/video/:/transcode/universal/ping", s.pingTranscode)

	// Endpoints Plex Web polls whose real content Clyde Instant does not have yet.
	for _, p := range []string{
		"/library/sections/{id}/prefs", "/activities",
		"/:/prefs", "/updater/status", "/playlists/all",
	} {
		get(p, empty)
	}
	mux.HandleFunc("PUT /updater/check", empty)

	return s.cors(s.auth(logRequests(mux)))
}

func empty(w http.ResponseWriter, r *http.Request) {
	writeNode(w, r, Container(A("size", 0), A("totalSize", 0), A("offset", 0)))
}

func token(r *http.Request) string {
	if t := r.Header.Get("X-Plex-Token"); t != "" {
		return t
	}
	return r.URL.Query().Get("X-Plex-Token")
}

// auth lets in the viewers Authorize accepts. /identity is public, as on PMS.
func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions || r.URL.Path == "/identity" {
			next.ServeHTTP(w, r)
			return
		}
		t := token(r)
		if t == "" {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		ok, err := s.Authorize(r.Context(), t)
		if err != nil {
			slog.Warn("token check failed", "err", err)
			http.Error(w, "token check failed", http.StatusServiceUnavailable)
			return
		}
		if !ok {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if s.Viewer != nil {
			id := s.Viewer(r.Context(), t)
			ctx := withViewer(r.Context(), id)
			if s.ShareFilters != nil {
				movies, tv := s.ShareFilters(ctx, id)
				ctx = withShareLimits(ctx, movies, tv)
			}
			r = r.WithContext(ctx)
		}
		r = withAway(withClientClass(r))
		next.ServeHTTP(w, r)
	})
}

// cors lets Plex Web, served from app.plex.tv or another server's /web, call
// Clyde Instant from the browser.
func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Add("Vary", "Origin")
			h.Set("Access-Control-Expose-Headers", "Location, Date")
			if r.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS, HEAD")
				if req := r.Header.Get("Access-Control-Request-Headers"); req != "" {
					h.Set("Access-Control-Allow-Headers", req)
				}
				h.Set("Access-Control-Allow-Private-Network", "true")
				h.Set("Access-Control-Max-Age", "86400")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// statusWriter remembers the status for the request log.
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// pictureRequest is a poster, artwork or photo request.
func pictureRequest(path string) bool {
	return strings.HasPrefix(path, "/photo/") || strings.HasSuffix(path, "/thumb") || strings.HasSuffix(path, "/art") ||
		strings.Contains(path, "/thumb/") || strings.Contains(path, "/art/") || strings.HasPrefix(path, "/images/")
}

// logRequests logs path and status only; the query carries the client token.
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		level := slog.LevelDebug
		if sw.status >= 400 {
			level = slog.LevelWarn
		}
		client := r.Header.Get("X-Plex-Product")
		if client == "" {
			client = r.URL.Query().Get("X-Plex-Product")
		}
		if level == slog.LevelDebug && pictureRequest(r.URL.Path) {
			return // posters and artwork: many, and never the problem
		}
		took := time.Since(start)
		args := []any{"method", r.Method, "path", r.URL.Path, "status", sw.status,
			"ms", took.Milliseconds(), "client", client}
		if sw.bytes > 1<<20 {
			// File and segment reads: how much went out and how fast, to
			// tell a player starved of data from one that decodes slowly.
			args = append(args, "mb", fmt.Sprintf("%.1f", float64(sw.bytes)/(1<<20)),
				"mbps", fmt.Sprintf("%.1f", float64(sw.bytes)*8/1e6/max(took.Seconds(), 0.001)))
			if rg := r.Header.Get("Range"); rg != "" {
				args = append(args, "range", rg)
			}
		}
		if sw.status >= 400 {
			// What was asked, minus the token, to diagnose clients.
			q := r.URL.Query()
			q.Del("X-Plex-Token")
			args = append(args, "query", q.Encode())
		}
		slog.Log(r.Context(), level, "request", args...)
	})
}
