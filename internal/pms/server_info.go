package pms

import (
	"context"
	"net/http"
	"strconv"
)

// What the server says about itself and its libraries.

func (s *Server) identity(w http.ResponseWriter, r *http.Request) {
	writeNode(w, r, Container(A("size", 0), A("apiVersion", "1.2.3"), A("claimed", true),
		A("machineIdentifier", s.MachineID), A("version", Version)))
}

func (s *Server) serverAttrs(r *http.Request) []Attr {
	name, owner := s.identityNames()
	pass, features := s.ownerSubscription()
	return []Attr{
		A("allowCameraUpload", false), A("allowChannelAccess", false), A("allowMediaDeletion", false),
		A("allowSharing", false), A("allowSync", false), A("allowTuners", false), A("apiVersion", "1.2.3"),
		A("backgroundProcessing", false), A("certificate", false), A("claimed", true), A("companionProxy", false),
		A("countryCode", ""), A("diagnostics", ""), A("eventStream", false),
		A("friendlyName", name), A("livetv", 0), A("machineIdentifier", s.MachineID),
		A("musicAnalysis", 0), A("myPlex", true), A("myPlexMappingState", "mapped"), A("myPlexSigninState", "ok"),
		A("myPlexSubscription", pass), A("myPlexUsername", owner), A("offlineTranscode", 0),
		A("ownerFeatures", features), A("platform", "Linux"), A("platformVersion", ""), A("pluginHost", false),
		A("pushNotifications", false), A("readOnlyLibraries", true), A("streamDisplayTitleIncludesFormat", true),
		A("streamingBrainABRVersion", 3), A("streamingBrainVersion", 2), A("sync", false),
		A("transcoderActiveVideoSessions", 0), A("transcoderAudio", browserRemux(r) && s.convertBrowserAudio()), A("transcoderLyrics", false),
		// Clyde Instant repackages (ffmpeg -c copy) but never re-encodes. Plex Web
		// refuses to play anything it cannot direct play unless
		// transcoderVideo is set; quality choices are ignored (always copy).
		// With direct play only, transcoderVideo is off: apps then play the
		// original whatever their quality setting, as with a NAS server.
		// Browsers are told the server can repackage (remux only), which is
		// all they are ever given.
		A("transcoderSubtitles", !s.directPlayOnly()), A("transcoderVideo", !s.directPlayOnly() || browserRemux(r)),
		A("transcoderVideoRemuxOnly", s.directPlayOnly() && browserRemux(r)),
		A("transcoderVideoBitrates", ""),
		A("transcoderVideoQualities", ""), A("transcoderVideoResolutions", ""),
		A("updatedAt", s.latestAdded()), A("updater", false), A("version", Version), A("voiceSearch", false),
	}
}

// myPlexAccount is the server's plex.tv sign-in as a real server reports it:
// signed in, and the owner's Plex Pass.
func (s *Server) myPlexAccount(w http.ResponseWriter, r *http.Request) {
	_, owner := s.identityNames()
	pass, features := s.ownerSubscription()
	state := "Inactive"
	if pass {
		state = "Active"
	}
	writeNode(w, r, N("MyPlex", "MyPlex", A("authToken", ""), A("username", owner),
		A("mappingState", "mapped"), A("mappingError", ""), A("signInState", "ok"),
		A("subscriptionActive", pass), A("subscriptionState", state), A("subscriptionFeatures", features)))
}

func (s *Server) root(w http.ResponseWriter, r *http.Request) {
	c := Container(s.serverAttrs(r)...)
	c.Add(N("Directory", "Directory", A("count", 1), A("key", "library"), A("title", "library")))
	writeNode(w, r, c)
}

func (s *Server) providers(w http.ResponseWriter, r *http.Request) {
	c := Container(s.serverAttrs(r)...)
	section := N("Directory", "Directory", A("agent", "tv.plex.agents.movie"), A("language", "en-US"),
		A("refreshing", false), A("scanner", "Plex Movie"), A("uuid", s.sectionUUID()),
		A("id", strconv.Itoa(moviesSectionID)), A("key", moviesSectionKey),
		A("hubKey", "/hubs/sections/1"), A("type", "movie"), A("title", s.moviesName()),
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
		N("Feature", "Feature", A("key", "/library/search"), A("type", "universalsearch")),
		N("Feature", "Feature", A("key", "/library/metadata"), A("type", "metadata")),
		N("Feature", "Feature", A("key", "/hubs/promoted"), A("type", "promoted")), // without it Plex Web shows no Home rows
		N("Feature", "Feature", A("key", "/hubs/continueWatching"), A("type", "continuewatching")),
		N("Feature", "Feature", A("flavor", "universal"), A("key", "/playQueues"), A("type", "playqueue")),
		N("Feature", "Feature", A("scrobbleKey", "/:/scrobble"), A("unscrobbleKey", "/:/unscrobble"),
			A("key", "/:/timeline"), A("type", "timeline")),
	)
	writeNode(w, r, c.Add(provider))
}

func (s *Server) latestAdded() int64 {
	var t int64
	for _, m := range s.Catalog.Row(context.Background(), "recent") {
		t = max(t, m.AddedAt)
	}
	return t
}
