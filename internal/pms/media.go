package pms

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
	"github.com/zab1996/clyde-instant/internal/lang"
)

// Movies and episodes as PMS describes them: media, parts and streams.

// itemContainer wraps one movie or episode, naming the library it is in.
func (s *Server) itemContainer(m *catalog.Movie) *Node {
	id, title, uuid := moviesSectionID, s.moviesName(), s.sectionUUID()
	if m.IsEpisode() {
		id, title, uuid = tvSectionID, s.tvName(), s.tvSectionUUID()
	}
	return Container(A("allowSync", false), A("identifier", libraryProvider), A("librarySectionID", id),
		A("librarySectionTitle", title), A("librarySectionUUID", uuid), A("mediaTagPrefix", mediaTagPrefix),
		A("mediaTagVersion", mediaTagVersion))
}

// withMarkers adds Skip Intro / Skip Credits ranges when the client asks
// (includeMarkers=1, sent when playback starts). PMS lists them in
// timeline order with final="1" only on credits that run to the end.
func (s *Server) withMarkers(r *http.Request, v *Node, m *catalog.Movie) *Node {
	if r.URL.Query().Get("includeMarkers") != "1" || s.Markers == nil {
		return v
	}
	for i, mk := range s.Markers(r.Context(), m) {
		n := N("Marker", "Marker", A("id", childID(m, i+1)), A("type", mk.Type),
			A("startTimeOffset", mk.StartMs), A("endTimeOffset", mk.EndMs))
		if mk.Final {
			n.Set("final", true)
		}
		v.Add(n)
	}
	return v
}

func partKey(m *catalog.Movie, tag string) string {
	return fmt.Sprintf("/library/parts/%d/%s/file.%s", m.ID, tag, m.Info().Container)
}

// movieNode renders a movie as PMS does. detail adds what /library/metadata
// returns beyond list views: streams, summary and part flags.
func (s *Server) movieNode(ctx context.Context, m *catalog.Movie, detail bool) *Node {
	mi := m.Info()
	v := N("Video", "Metadata",
		A("ratingKey", strconv.Itoa(m.ID)), A("key", fmt.Sprintf("/library/metadata/%d", m.ID)),
		A("guid", fmt.Sprintf("com.plexapp.agents.themoviedb://%d?lang=en", m.TMDBID)),
		A("type", "movie"), A("title", m.Title), A("librarySectionTitle", s.moviesName()),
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
		v.Set("thumb", s.imageURL(m, "thumb"))
	}
	if hasImage(m, "art") {
		v.Set("art", s.imageURL(m, "art"))
	}

	v.Add(s.mediaFor(ctx, m, detail))
	if hasImage(m, "thumb") {
		v.Add(N("Image", "Image", A("alt", m.Title), A("type", "coverPoster"), A("url", s.imageURL(m, "thumb"))))
	}
	if hasImage(m, "art") {
		v.Add(N("Image", "Image", A("alt", m.Title), A("type", "background"), A("url", s.imageURL(m, "art"))))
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
	if detail && !m.IsEpisode() {
		addCredits(v, m.Cast, m.Directors, m.Writers)
	}
	return v
}

// addCredits adds cast and crew the way PMS lists them on a details page:
// Director and Writer tags, then Role with the character and a photo.
func addCredits(n *Node, cast []catalog.Person, directors, writers []string) {
	for i, d := range directors {
		n.Add(N("Director", "Director", A("id", i+1), A("filter", fmt.Sprintf("director=%d", i+1)), A("tag", d)))
	}
	for i, w := range writers {
		n.Add(N("Writer", "Writer", A("id", i+1), A("filter", fmt.Sprintf("writer=%d", i+1)), A("tag", w)))
	}
	for i, p := range cast {
		r := N("Role", "Role", A("id", i+1), A("filter", fmt.Sprintf("actor=%d", i+1)), A("tag", p.Name))
		if p.Role != "" {
			r.Set("role", p.Role)
		}
		if p.Photo != "" {
			r.Set("thumb", "https://image.tmdb.org/t/p/w185"+p.Photo)
		}
		n.Add(r)
	}
}

// mediaNode lists the media and, in detail, its streams. hideImageSubs
// (direct play only) leaves out PGS/VobSub tracks: picking one makes Plex
// convert the video to burn it in. A downloaded SRT stands in for them.
func mediaNode(m *catalog.Movie, tag string, detail, hideImageSubs bool) *Node {
	mi := m.Info()
	if mi.Placeholder {
		// Not probed yet: no release is picked, so nothing is known about the
		// file. Saying nothing, as for a title whose file is being analysed,
		// beats a guess: apps choose direct play and their decoder from these
		// fields, and a guessed "H.264 1080p" for what turns out to be 4K HEVC
		// can set them up wrong. They ask again at Play, which waits for it.
		return blankMedia(m, tag, mi)
	}
	media := N("Media", "Media", A("id", m.ID), A("duration", mi.DurationMs))
	media.Set("bitrate", mi.BitrateK).Set("container", mi.Container)
	if vs := mi.Video(); vs != nil {
		media.Set("width", vs.Width).Set("height", vs.Height).Set("videoCodec", plexCodec(vs.Codec)).
			Set("videoResolution", resolutionLabel(vs.Width, vs.Height)).Set("videoFrameRate", frameRateLabel(vs.FrameRate)).
			Set("aspectRatio", aspect(vs.Width, vs.Height))
		if vs.Profile != "" {
			media.Set("videoProfile", vs.Profile)
		}
	}
	if as := mi.Audio(); as != nil {
		media.Set("audioCodec", plexCodec(as.Codec)).Set("audioChannels", as.Channels)
	}
	part := N("Part", "Part", A("id", m.ID), A("key", partKey(m, tag)), A("duration", mi.DurationMs),
		A("file", partFileName(m, mi)), A("size", mi.Size), A("container", mi.Container))
	if vs := mi.Video(); vs != nil && vs.Profile != "" {
		part.Set("videoProfile", vs.Profile)
	}
	// Track details only once the release is known. A placeholder's made-up
	// tracks looked complete to apps that cache the details page and play from
	// it (Plezy): they played without the real tracks and subtitles. Without
	// them they ask again at Play, which waits for the release (metadata).
	if detail && !mi.Placeholder {
		part.Set("accessible", true).Set("exists", true)
		audioSelected := false
		for i, st := range mi.Streams {
			if hideImageSubs && st.Type == 3 && compat.ImageSubtitle(st.Codec) {
				continue
			}
			selected := st.Type == 2 && !audioSelected
			audioSelected = audioSelected || selected
			part.Add(streamNode(childID(m, i+1), st, mi.BitrateK, selected))
		}
		for k, sc := range m.Sidecars() {
			if k >= maxSidecars {
				break
			}
			part.Add(sidecarNode(m, k, sc))
		}
	}
	return media.Add(part)
}

// blankMedia is a title's media with nothing said about the file.
func blankMedia(m *catalog.Movie, tag string, mi *catalog.MediaInfo) *Node {
	return N("Media", "Media", A("id", m.ID), A("duration", mi.DurationMs)).Add(
		N("Part", "Part", A("id", m.ID), A("key", partKey(m, tag)), A("duration", mi.DurationMs),
			A("file", partFileName(m, mi))))
}

// childID numbers an item's streams and markers. Plex Web is JavaScript,
// where numbers above 2^53 lose their last digits: an episode's key times a
// hundred would give all its streams one id. Cutting the key to 45 bits keeps
// the result exact; films' keys fit as they are.
func childID(m *catalog.Movie, n int) int { return m.ID%(1<<45)*100 + n }

// Sidecar subtitles are numbered after the embedded tracks: 80 + k. The
// address they are fetched from is text, so it keeps the whole item key.
const (
	sidecarBase = 80
	maxSidecars = 19
)

func sidecarKey(m *catalog.Movie, k int) string {
	return fmt.Sprintf("/library/streams/%d", m.ID*100+sidecarBase+k)
}

// sidecarNode is an external subtitle the way PMS lists a .srt beside a
// file: no index, a key to fetch it from, codec and format srt.
func sidecarNode(m *catalog.Movie, k int, sc catalog.Sidecar) *Node {
	title := sc.Name + " (SRT External)"
	if sc.HI {
		title = sc.Name + " SDH (SRT External)"
	}
	extended, provider := title, sc.Provider
	if provider != "" { // a pending one has none yet
		extended += " · " + provider
	}
	n := N("Stream", "Stream", A("id", childID(m, sidecarBase+k)), A("streamType", 3), A("codec", "srt"), A("format", "srt"),
		A("key", sidecarKey(m, k)), A("languageCode", sc.Code2), A("language", sc.Name),
		A("languageTag", sc.Language), A("displayTitle", title), A("extendedDisplayTitle", extended))
	if provider != "" {
		n.Set("title", provider)
	}
	if sc.HI {
		n.Set("hearingImpaired", true)
	}
	if sc.Selected {
		n.Set("selected", true)
	}
	return n
}

func streamNode(id int, st catalog.Stream, bitrateK int, selected bool) *Node {
	n := N("Stream", "Stream", A("id", id), A("streamType", st.Type), A("codec", plexCodec(st.Codec)), A("index", st.Index))
	name := languageName(st.Language)
	if st.Language != "" && st.Language != "und" {
		n.Set("languageCode", st.Language).Set("language", name)
		// PMS always gives it; apps may name the track by it.
		if tag := lang.Tag(st.Language); tag != "" {
			n.Set("languageTag", tag)
		}
	}
	switch st.Type {
	case 1:
		title := videoTitle(st)
		n.Set("bitrate", bitrateK).Set("width", st.Width).Set("height", st.Height).
			Set("codedWidth", st.Width).Set("codedHeight", st.Height).Set("frameRate", st.FrameRate).
			Set("bitDepth", st.BitDepth).Set("level", st.Level).Set("scanType", "progressive").
			Set("displayTitle", title).Set("extendedDisplayTitle", title)
		if st.Profile != "" {
			n.Set("profile", st.Profile)
		}
		// Colour and Dolby Vision as PMS lists them: apps choose direct
		// play and set up their decoder and screen (HDR, DV) from these.
		for _, kv := range [][2]string{{"chromaLocation", st.ChromaLocation}, {"chromaSubsampling", st.Chroma},
			{"colorPrimaries", st.ColorPrimaries}, {"colorRange", st.ColorRange}, {"colorSpace", st.ColorSpace}, {"colorTrc", st.ColorTrc}} {
			if kv[1] != "" && kv[1] != "unknown" {
				n.Set(kv[0], kv[1])
			}
		}
		if st.RefFrames > 0 {
			n.Set("refFrames", st.RefFrames)
		}
		if d := st.DOVI; d != nil {
			n.Set("DOVIBLCompatID", d.BLCompatID).Set("DOVIBLPresent", d.BLPresent).Set("DOVIELPresent", d.ELPresent).
				Set("DOVILevel", d.Level).Set("DOVIPresent", true).Set("DOVIProfile", d.Profile).
				Set("DOVIRPUPresent", d.RPUPresent).Set("DOVIVersion", d.Version)
		}
	case 2:
		title := fmt.Sprintf("%s (%s %s)", orUnknown(name), strings.ToUpper(st.Codec), channelLabel(st.Channels))
		if st.ChannelLayout != "" {
			n.Set("audioChannelLayout", st.ChannelLayout)
		}
		n.Set("channels", st.Channels).Set("samplingRate", st.SampleRate).Set("selected", selected).
			Set("displayTitle", title).Set("extendedDisplayTitle", title)
	case 3:
		// As PMS names them: "English (SRT)", "English SDH (SRT)",
		// "English (PGS Forced)"; the track's own name leads the long one.
		hi, forced := subFlags(st)
		label := orUnknown(name)
		if hi {
			label += " SDH"
		}
		format := strings.ToUpper(plexCodec(st.Codec))
		if forced {
			format += " Forced"
		}
		title := label + " (" + format + ")"
		extended := title
		if st.Title != "" {
			extended = st.Title + " (" + orUnknown(name) + " " + format + ")"
			n.Set("title", st.Title)
		}
		n.Set("displayTitle", title).Set("extendedDisplayTitle", extended)
		if forced {
			n.Set("forced", true)
		}
		if hi {
			n.Set("hearingImpaired", true)
		}
		if st.Default {
			n.Set("default", true)
		}
	}
	return n
}

// videoTitle is PMS's name for a video track: "4K DoVi/HDR10 (HEVC Main 10)",
// "1080p (H.264)".
func videoTitle(st catalog.Stream) string {
	res := resolutionName(st.Width, st.Height)
	var hdr string
	switch st.ColorTrc {
	case "smpte2084":
		hdr = "HDR10"
	case "arib-std-b67":
		hdr = "HLG"
	}
	if st.DOVI != nil {
		switch {
		case hdr != "" && st.DOVI.BLCompatID != 0:
			hdr = "DoVi/" + hdr
		default:
			hdr = "DoVi"
		}
	}
	if hdr != "" {
		res += " " + hdr
	}
	codec := strings.ToUpper(codecLabel(st.Codec))
	if st.Codec == "hevc" && st.Profile == "main 10" {
		codec += " Main 10"
	}
	return fmt.Sprintf("%s (%s)", res, codec)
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

// resolutionName is the label as people read it: 4K, 1080p, SD.
func resolutionName(w, h int) string {
	switch l := resolutionLabel(w, h); l {
	case "4k", "sd":
		return strings.ToUpper(l)
	default:
		return l + "p"
	}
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
	if name := lang.Name(code); name != "" {
		return name
	}
	return code
}

func orUnknown(s string) string {
	if s == "" || s == "und" {
		return "Unknown"
	}
	return s
}

func partFileName(m *catalog.Movie, mi *catalog.MediaInfo) string {
	if !m.Remote() {
		return filepath.Base(m.File)
	}
	return fmt.Sprintf("%s (%d).%s", m.Title, m.Year, mi.Container)
}

// mediaFor is m's Media as the viewer gets it: their sound track and
// subtitle on, once a subtitle they picked from the search is downloaded.
func (s *Server) mediaFor(ctx context.Context, m *catalog.Movie, detail bool) *Node {
	s.waitSubPick(ctx, m)
	return s.withAudio(ctx, m, s.withSubChoice(ctx, m, mediaNode(m, s.tagOf(ctx, m), detail, s.hidesImageSubs(ctx))))
}

// plexCodec is the name PMS gives a codec ffprobe names codec: the apps
// decide from it what they can play themselves. Plex for Roku did not know
// "subrip" (PMS says "srt") and asked for a direct stream when one of the
// file's own subtitles was picked.
func plexCodec(codec string) string {
	c := strings.ToLower(codec)
	if strings.HasPrefix(c, "pcm_") && c != "pcm_bluray" {
		return "pcm"
	}
	switch c {
	case "subrip":
		return "srt"
	case "hdmv_pgs_subtitle", "pgssub":
		return "pgs"
	case "dvd_subtitle", "dvdsub":
		return "vobsub"
	case "dvb_subtitle":
		return "dvb_subtitle"
	case "webvtt":
		return "vtt"
	case "dts":
		return "dca"
	}
	return c
}
