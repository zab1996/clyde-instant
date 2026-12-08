package pms

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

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

func (s *Server) identity(w http.ResponseWriter, r *http.Request) {
	writeNode(w, r, Container(A("size", 0), A("apiVersion", "1.2.3"), A("claimed", true),
		A("machineIdentifier", s.MachineID), A("version", Version)))
}

func (s *Server) serverAttrs(r *http.Request) []Attr {
	name, owner := s.identityNames()
	return []Attr{
		A("allowCameraUpload", false), A("allowChannelAccess", false), A("allowMediaDeletion", false),
		A("allowSharing", false), A("allowSync", false), A("allowTuners", false), A("apiVersion", "1.2.3"),
		A("backgroundProcessing", false), A("certificate", false), A("claimed", true), A("companionProxy", false),
		A("countryCode", ""), A("diagnostics", ""), A("eventStream", false),
		A("friendlyName", name), A("livetv", 0), A("machineIdentifier", s.MachineID),
		A("musicAnalysis", 0), A("myPlex", true), A("myPlexMappingState", "mapped"), A("myPlexSigninState", "ok"),
		A("myPlexSubscription", false), A("myPlexUsername", owner), A("offlineTranscode", 0),
		A("ownerFeatures", ""), A("platform", "Linux"), A("platformVersion", ""), A("pluginHost", false),
		A("pushNotifications", false), A("readOnlyLibraries", true), A("streamDisplayTitleIncludesFormat", true),
		A("streamingBrainABRVersion", 3), A("streamingBrainVersion", 2), A("sync", false),
		A("transcoderActiveVideoSessions", 0), A("transcoderAudio", false), A("transcoderLyrics", false),
		// Clyde Instant repackages (ffmpeg -c copy) but never re-encodes. Plex Web
		// refuses to play anything it cannot direct play unless
		// transcoderVideo is set; quality choices are ignored (always copy).
		// With direct play only, transcoderVideo is off: apps then play the
		// original whatever their quality setting, as with a NAS server.
		// Browsers are told the server can repackage (remux only), which is
		// all they are ever given.
		A("transcoderSubtitles", false), A("transcoderVideo", !s.directPlayOnly() || browserRemux(r)),
		A("transcoderVideoRemuxOnly", s.directPlayOnly() && browserRemux(r)),
		A("transcoderVideoBitrates", ""),
		A("transcoderVideoQualities", ""), A("transcoderVideoResolutions", ""),
		A("updatedAt", s.latestAdded()), A("updater", false), A("version", Version), A("voiceSearch", false),
	}
}

func (s *Server) root(w http.ResponseWriter, r *http.Request) {
	c := Container(s.serverAttrs(r)...)
	c.Add(N("Directory", "Directory", A("count", 1), A("key", "library"), A("title", "library")))
	writeNode(w, r, c)
}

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

func (s *Server) latestAdded() int64 {
	var t int64
	for _, m := range s.Catalog.Row(context.Background(), "recent") {
		t = max(t, m.AddedAt)
	}
	return t
}

func (s *Server) providers(w http.ResponseWriter, r *http.Request) {
	c := Container(s.serverAttrs(r)...)
	section := N("Directory", "Directory", A("agent", "tv.plex.agents.movie"), A("language", "en-US"),
		A("refreshing", false), A("scanner", "Plex Movie"), A("uuid", s.sectionUUID()),
		A("id", strconv.Itoa(moviesSectionID)), A("key", moviesSectionKey),
		A("hubKey", "/hubs/sections/1"), A("type", "movie"), A("title", "Movies"),
		A("updatedAt", s.latestAdded()), A("scannedAt", s.latestAdded()))
	section.Add(
		N("Pivot", "Pivot", A("id", "recommended"), A("key", "/hubs/sections/1"), A("type", "hub"),
			A("title", "Recommended"), A("context", "content.discover"), A("symbol", "star")),
		N("Pivot", "Pivot", A("id", "library"), A("key", "/library/sections/1/all?type=1"), A("type", "list"),
			A("title", "Library"), A("context", "content.library"), A("symbol", "library")))
	content := N("Feature", "Feature", A("key", "/library/sections"), A("type", "content")).Add(
		N("Directory", "Directory", A("hubKey", "/hubs"), A("title", "Home")), section)
	if s.TV != nil {
		content.Add(s.tvProviderSection())
	}
	provider := N("MediaProvider", "MediaProvider", A("identifier", libraryProvider), A("title", "Library"),
		A("types", "video"), A("protocols", "stream")).Add(
		content,
		N("Feature", "Feature", A("key", "/hubs/search"), A("type", "search")),
		N("Feature", "Feature", A("key", "/library/metadata"), A("type", "metadata")),
		N("Feature", "Feature", A("flavor", "universal"), A("key", "/playQueues"), A("type", "playqueue")),
		N("Feature", "Feature", A("scrobbleKey", "/:/scrobble"), A("unscrobbleKey", "/:/unscrobble"),
			A("key", "/:/timeline"), A("type", "timeline")),
	)
	writeNode(w, r, c.Add(provider))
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
	// Opening a title resolves it, so Play already has real media info.
	// A failure still shows the title; Play retries.
	if s.needsResolve(r, m) {
		if err := s.Resolve(r.Context(), m); err != nil {
			slog.Warn("resolve on open failed", "movie", m.Title, "err", err)
		}
	}
	c := Container(A("allowSync", false), A("identifier", libraryProvider),
		A("librarySectionID", moviesSectionID), A("librarySectionTitle", "Movies"),
		A("librarySectionUUID", s.sectionUUID()), A("mediaTagPrefix", mediaTagPrefix),
		A("mediaTagVersion", mediaTagVersion))
	writeNode(w, r, c.Add(s.withMarkers(r, s.movieNode(r.Context(), m, true), m)))
}

// withMarkers adds Skip Intro / Skip Credits ranges when the client asks
// (includeMarkers=1, sent when playback starts). PMS lists them in
// timeline order with final="1" only on credits that run to the end.
func (s *Server) withMarkers(r *http.Request, v *Node, m *catalog.Movie) *Node {
	if r.URL.Query().Get("includeMarkers") != "1" || s.Markers == nil {
		return v
	}
	for i, mk := range s.Markers(r.Context(), m) {
		n := N("Marker", "Marker", A("id", m.ID*100+i+1), A("type", mk.Type),
			A("startTimeOffset", mk.StartMs), A("endTimeOffset", mk.EndMs))
		if mk.Final {
			n.Set("final", true)
		}
		v.Add(n)
	}
	return v
}

func imageURL(m *catalog.Movie, kind string) string {
	return fmt.Sprintf("/library/metadata/%d/%s/%d", m.ID, kind, m.AddedAt)
}

func partKey(m *catalog.Movie) string {
	return fmt.Sprintf("/library/parts/%d/%d/file.%s", m.ID, m.AddedAt, m.Info().Container)
}

// movieNode renders a movie as PMS does. detail adds what /library/metadata
// returns beyond list views: streams, summary and part flags.
func (s *Server) movieNode(ctx context.Context, m *catalog.Movie, detail bool) *Node {
	mi := m.Info()
	v := N("Video", "Metadata",
		A("ratingKey", strconv.Itoa(m.ID)), A("key", fmt.Sprintf("/library/metadata/%d", m.ID)),
		A("guid", fmt.Sprintf("com.plexapp.agents.themoviedb://%d?lang=en", m.TMDBID)),
		A("type", "movie"), A("title", m.Title), A("librarySectionTitle", "Movies"),
		A("librarySectionID", moviesSectionID), A("librarySectionKey", moviesSectionKey),
		A("year", m.Year), A("duration", mi.DurationMs), A("addedAt", m.AddedAt), A("updatedAt", m.AddedAt))
	if m.Studio != "" {
		v.Set("studio", m.Studio)
	}
	if m.ContentRating != "" {
		v.Set("contentRating", m.ContentRating)
	}
	if m.Summary != "" {
		v.Set("summary", m.Summary)
	}
	if m.Tagline != "" {
		v.Set("tagline", m.Tagline)
	}
	if m.Released != "" {
		v.Set("originallyAvailableAt", m.Released)
	}
	if hasImage(m, "thumb") {
		v.Set("thumb", imageURL(m, "thumb"))
	}
	if hasImage(m, "art") {
		v.Set("art", imageURL(m, "art"))
	}

	v.Add(mediaNode(m, detail, s.directPlayOnly()))
	if hasImage(m, "thumb") {
		v.Add(N("Image", "Image", A("alt", m.Title), A("type", "coverPoster"), A("url", imageURL(m, "thumb"))))
	}
	if hasImage(m, "art") {
		v.Add(N("Image", "Image", A("alt", m.Title), A("type", "background"), A("url", imageURL(m, "art"))))
	}
	for i, g := range m.Genres {
		v.Add(N("Genre", "Genre", A("id", i+1), A("filter", fmt.Sprintf("genre=%d", i+1)), A("tag", g)))
	}
	s.watchAttrs(ctx, v, m)
	if m.IsEpisode() {
		s.episodeAttrs(v, m)
	} else if detail && m.TMDBID != 0 {
		v.Add(N("Guid", "Guid", A("id", fmt.Sprintf("tmdb://%d", m.TMDBID))))
	}
	return v
}

// mediaNode lists the media and, in detail, its streams. hideImageSubs
// (direct play only) leaves out PGS/VobSub tracks: picking one makes Plex
// convert the video to burn it in. A downloaded SRT stands in for them.
func mediaNode(m *catalog.Movie, detail, hideImageSubs bool) *Node {
	mi := m.Info()
	media := N("Media", "Media", A("id", m.ID), A("duration", mi.DurationMs), A("bitrate", mi.BitrateK),
		A("container", mi.Container))
	if vs := mi.Video(); vs != nil {
		media.Set("width", vs.Width).Set("height", vs.Height).Set("videoCodec", vs.Codec).
			Set("videoResolution", resolutionLabel(vs.Width, vs.Height)).Set("videoFrameRate", frameRateLabel(vs.FrameRate)).
			Set("aspectRatio", aspect(vs.Width, vs.Height))
		if vs.Profile != "" {
			media.Set("videoProfile", vs.Profile)
		}
	}
	if as := mi.Audio(); as != nil {
		media.Set("audioCodec", as.Codec).Set("audioChannels", as.Channels)
	}
	part := N("Part", "Part", A("id", m.ID), A("key", partKey(m)), A("duration", mi.DurationMs),
		A("file", partFileName(m, mi)), A("size", mi.Size), A("container", mi.Container))
	if vs := mi.Video(); vs != nil && vs.Profile != "" {
		part.Set("videoProfile", vs.Profile)
	}
	if detail {
		part.Set("accessible", true).Set("exists", true)
		audioSelected := false
		for i, st := range mi.Streams {
			if hideImageSubs && st.Type == 3 && compat.ImageSubtitle(st.Codec) {
				continue
			}
			selected := st.Type == 2 && !audioSelected
			audioSelected = audioSelected || selected
			part.Add(streamNode(m.ID*100+i+1, st, mi.BitrateK, selected))
		}
		for k, sc := range m.Sidecars() {
			if k >= maxSidecars {
				break
			}
			part.Add(sidecarNode(sidecarID(m, k), sc))
		}
	}
	return media.Add(part)
}

// Sidecar subtitles get stream ids after the embedded tracks':
// movie id * 100 + 80 + k.
const (
	sidecarBase = 80
	maxSidecars = 19
)

func sidecarID(m *catalog.Movie, k int) int { return m.ID*100 + sidecarBase + k }

// sidecarNode is an external subtitle the way PMS lists a .srt beside a
// file: no index, a key to fetch it from, codec and format srt.
func sidecarNode(id int, sc catalog.Sidecar) *Node {
	title := sc.Name + " (SRT External)"
	if sc.HI {
		title = sc.Name + " SDH (SRT External)"
	}
	n := N("Stream", "Stream", A("id", id), A("streamType", 3), A("codec", "srt"), A("format", "srt"),
		A("key", fmt.Sprintf("/library/streams/%d", id)), A("languageCode", sc.Code2), A("language", sc.Name),
		A("languageTag", sc.Language), A("displayTitle", title), A("extendedDisplayTitle", title+" · "+sc.Provider),
		A("title", sc.Provider))
	if sc.HI {
		n.Set("hearingImpaired", true)
	}
	if sc.Selected {
		n.Set("selected", true)
	}
	return n
}

// sidecarFile serves an external subtitle by its stream id.
func (s *Server) sidecarFile(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id%100 < sidecarBase {
		http.NotFound(w, r)
		return
	}
	m := s.item(r.Context(), id/100)
	if m == nil {
		http.NotFound(w, r)
		return
	}
	scs := m.Sidecars()
	k := id%100 - sidecarBase
	if k >= len(scs) {
		http.NotFound(w, r)
		return
	}
	data, err := os.ReadFile(scs[k].Path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/srt; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Write(data)
}

func streamNode(id int, st catalog.Stream, bitrateK int, selected bool) *Node {
	n := N("Stream", "Stream", A("id", id), A("streamType", st.Type), A("codec", st.Codec), A("index", st.Index))
	lang := languageName(st.Language)
	if st.Language != "" && st.Language != "und" {
		n.Set("languageCode", st.Language).Set("language", lang)
	}
	switch st.Type {
	case 1:
		title := fmt.Sprintf("%s (%s)", resolutionLabel(st.Width, st.Height)+"p", strings.ToUpper(codecLabel(st.Codec)))
		n.Set("bitrate", bitrateK).Set("width", st.Width).Set("height", st.Height).
			Set("codedWidth", st.Width).Set("codedHeight", st.Height).Set("frameRate", st.FrameRate).
			Set("bitDepth", st.BitDepth).Set("level", st.Level).Set("scanType", "progressive").
			Set("displayTitle", title).Set("extendedDisplayTitle", title)
		if st.Profile != "" {
			n.Set("profile", st.Profile)
		}
	case 2:
		title := fmt.Sprintf("%s (%s %s)", orUnknown(lang), strings.ToUpper(st.Codec), channelLabel(st.Channels))
		n.Set("channels", st.Channels).Set("samplingRate", st.SampleRate).Set("selected", selected).
			Set("displayTitle", title).Set("extendedDisplayTitle", title)
	case 3:
		n.Set("displayTitle", orUnknown(lang)).Set("extendedDisplayTitle", orUnknown(lang))
	}
	return n
}

// resolutionLabel names a resolution the way PMS does: scope films
// (1920x800) still count as 1080 because width decides as well.
func resolutionLabel(w, h int) string {
	switch {
	case h >= 2000 || w >= 3800:
		return "4k"
	case h >= 1000 || w >= 1900:
		return "1080"
	case h >= 700 || w >= 1200:
		return "720"
	case h >= 560:
		return "576"
	case h >= 470:
		return "480"
	}
	return "sd"
}

func frameRateLabel(fps float64) string {
	switch {
	case fps > 49:
		return "60p"
	case fps > 29.5:
		return "30p"
	case fps > 24.5:
		return "PAL"
	case fps > 0:
		return "24p"
	}
	return ""
}

func aspect(w, h int) float64 {
	if h == 0 {
		return 0
	}
	return float64(int(float64(w)/float64(h)*100+0.5)) / 100
}

func codecLabel(c string) string {
	switch c {
	case "h264":
		return "H.264"
	case "hevc":
		return "HEVC"
	}
	return c
}

func channelLabel(ch int) string {
	switch ch {
	case 1:
		return "Mono"
	case 2:
		return "Stereo"
	case 6:
		return "5.1"
	case 8:
		return "7.1"
	}
	return strconv.Itoa(ch) + "ch"
}

func languageName(code string) string {
	switch code {
	case "eng":
		return "English"
	case "fre", "fra":
		return "French"
	case "spa":
		return "Spanish"
	case "ger", "deu":
		return "German"
	case "jpn":
		return "Japanese"
	case "kor":
		return "Korean"
	}
	return code
}

func orUnknown(s string) string {
	if s == "" || s == "und" {
		return "Unknown"
	}
	return s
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
			w.Write(b)
			return
		}
	}
	http.NotFound(w, r)
}

func hasImage(m *catalog.Movie, kind string) bool {
	if kind == "art" {
		return m.Art != "" || m.ArtPath != ""
	}
	return m.Poster != "" || m.PosterPath != ""
}

func partFileName(m *catalog.Movie, mi *catalog.MediaInfo) string {
	if !m.Remote() {
		return filepath.Base(m.File)
	}
	return fmt.Sprintf("%s (%d).%s", m.Title, m.Year, mi.Container)
}

// plexAvatar is a Plex account's picture.
var plexAvatar = regexp.MustCompile(`^https://plex\.tv/users/[0-9a-zA-Z]+/avatar(\?[0-9a-z=&]*)?$`)

// photoTranscode serves the original image; resizing comes later. Account
// pictures are on plex.tv, and only those are sent elsewhere.
func (s *Server) photoTranscode(w http.ResponseWriter, r *http.Request) {
	u := r.URL.Query().Get("url")
	if plexAvatar.MatchString(u) {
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

func (s *Server) partFile(w http.ResponseWriter, r *http.Request) {
	m := s.movieByPath(w, r)
	if m == nil {
		return
	}
	// Clients read the part directly only when they direct play it.
	key := clientKey(r)
	s.sessions.touch(r, m, func(ss *Session) { ss.Mode = ModeDirectPlay })
	w = &countingWriter{ResponseWriter: w, add: func(n int64) { s.sessions.addBytes(key, "", n) }}
	if m.Remote() {
		if !s.ensureResolved(w, r, m) {
			return
		}
		s.sessions.touch(r, m, nil) // pick up the resolved release
		err := proxyRange(w, r, m.StreamURL())
		if err != nil && s.Refresh != nil && r.Context().Err() == nil {
			// Same-release failover: a fresh link for the same file.
			slog.Warn("stream failed; getting a fresh link for the same release", "movie", m.Title, "err", err)
			if rerr := s.Refresh(r.Context(), m); rerr == nil {
				s.sessions.touch(r, m, nil)
				err = proxyRange(w, r, m.StreamURL())
			} else {
				slog.Warn("failover failed", "movie", m.Title, "err", rerr)
			}
		}
		if err != nil {
			if r.Context().Err() == nil {
				slog.Warn("upstream read failed", "movie", m.Title, "err", err)
			}
			http.Error(w, err.Error(), http.StatusBadGateway)
		}
		return
	}
	f, err := os.Open(m.File)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.ServeContent(w, r, filepath.Base(m.File), st.ModTime(), f)
}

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
