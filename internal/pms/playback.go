package pms

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/stream"
)

// playQueue is what a client plays in order: one movie, or episodes for
// continuous play. Item ids are the queue id * 1000 + position.
type playQueue struct {
	id       int
	items    []int // ratingKeys
	selected int   // index into items
}

// keepQueues is how many play queues are remembered; a client asks again only
// for the one it is playing.
const keepQueues = 500

func (pq *playQueue) itemID(i int) int { return pq.id*1000 + i + 1 }

var metadataRef = regexp.MustCompile(`/library/metadata/(\d+)`)

func (s *Server) movieFromRef(ctx context.Context, ref string) *catalog.Movie {
	m := metadataRef.FindStringSubmatch(ref)
	if m == nil {
		return nil
	}
	id, _ := strconv.Atoi(m[1])
	return s.item(context.WithoutCancel(ctx), id)
}

func (s *Server) createPlayQueue(w http.ResponseWriter, r *http.Request) {
	uri := r.URL.Query().Get("uri")
	items, selected := s.queueItems(r.Context(), playFrom(uri, r.URL.Query().Get("key")))
	if len(items) == 0 {
		slog.Warn("play queue for an unknown item", "uri", uri)
		http.Error(w, "unknown item", http.StatusBadRequest)
		return
	}
	for i := range items {
		items[i] = s.view(r.Context(), items[i])
	}
	m := items[selected]
	// Play is starting: resolve now so the queue carries real media info
	// and skip markers. Later episodes resolve when they come up.
	if !s.ensureResolved(w, r, m) {
		return
	}
	s.playStarting(r.Context(), m, false)
	s.mu.Lock()
	if s.playQueues == nil {
		s.playQueues = map[int]*playQueue{}
	}
	s.nextPQ++
	pq := &playQueue{id: s.nextPQ, selected: selected}
	for _, it := range items {
		pq.items = append(pq.items, it.ID)
	}
	s.playQueues[pq.id] = pq
	delete(s.playQueues, pq.id-keepQueues)
	s.mu.Unlock()
	writeNode(w, r, s.playQueueNode(r, pq, items))
}

// playFrom picks what a new play queue starts at. Roku (and other apps)
// send the show or season as uri and the episode the viewer pressed Play on
// as key; key wins when it names an episode of that show, otherwise the uri
// is used as before.
func playFrom(uri, key string) string {
	um := metadataRef.FindStringSubmatch(uri)
	km := metadataRef.FindStringSubmatch(key)
	if um == nil || km == nil || um[1] == km[1] {
		return uri
	}
	uid, _ := strconv.Atoi(um[1])
	kid, _ := strconv.Atoi(km[1])
	ukind, ushow, useason, _ := catalog.ParseKey(uid)
	kkind, kshow, kseason, _ := catalog.ParseKey(kid)
	if kkind != catalog.KindEpisode || kshow != ushow {
		return uri
	}
	switch {
	case ukind == catalog.KindShow, ukind == catalog.KindSeason && useason == kseason:
		return key
	}
	return uri
}

// queueItems turns a play queue uri into what to play: a movie or episode
// (with the rest of its season after an episode), a season's episodes, or
// a show from its first episode (first season queued).
func (s *Server) queueItems(ctx context.Context, uri string) ([]*catalog.Movie, int) {
	mm := metadataRef.FindStringSubmatch(uri)
	if mm == nil {
		return nil, 0
	}
	id, _ := strconv.Atoi(mm[1])
	if sh, se := s.tvItem(ctx, id); sh != nil {
		if se == nil {
			if len(sh.Seasons) == 0 {
				return nil, 0
			}
			se = sh.Seasons[0]
		}
		return slices.Clone(s.TV.Episodes(ctx, sh, se.Number)), 0
	}
	m := s.item(ctx, id)
	if m == nil {
		return nil, 0
	}
	if m.IsEpisode() && s.TV != nil {
		eps := s.TV.Episodes(ctx, m.Show, m.Season)
		for i, e := range eps {
			if e.ID == m.ID {
				return slices.Clone(eps[i:]), 0
			}
		}
	}
	return []*catalog.Movie{m}, 0
}

func (s *Server) getPlayQueue(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	s.mu.Lock()
	pq := s.playQueues[id]
	s.mu.Unlock()
	if pq == nil {
		http.NotFound(w, r)
		return
	}
	var items []*catalog.Movie
	for _, key := range pq.items {
		if m := s.item(r.Context(), key); m != nil {
			items = append(items, m)
		}
	}
	if len(items) == 0 {
		http.NotFound(w, r)
		return
	}
	writeNode(w, r, s.playQueueNode(r, pq, items))
}

func (s *Server) playQueueNode(r *http.Request, pq *playQueue, items []*catalog.Movie) *Node {
	sel := min(pq.selected, len(items)-1)
	m := items[sel]
	c := Container(A("size", len(items)), A("identifier", libraryProvider), A("mediaTagPrefix", mediaTagPrefix),
		A("mediaTagVersion", mediaTagVersion), A("playQueueID", pq.id), A("playQueueSelectedItemID", pq.itemID(sel)),
		A("playQueueSelectedItemOffset", 0), A("playQueueSelectedMetadataItemID", strconv.Itoa(m.ID)),
		A("playQueueShuffled", false), A("playQueueSourceURI", fmt.Sprintf("library://x/item/%%2Flibrary%%2Fmetadata%%2F%d", m.ID)),
		A("playQueueTotalCount", len(items)), A("playQueueVersion", 1))
	for i, it := range items {
		node := s.movieNode(r.Context(), it, true)
		if i == sel {
			node = s.withMarkers(r, node, it)
		}
		node.Attrs = append([]Attr{A("playQueueItemID", pq.itemID(i))}, node.Attrs...)
		c.Add(node)
	}
	return c
}

func (s *Server) timeline(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	slog.Debug("timeline", "ratingKey", q.Get("ratingKey"), "state", q.Get("state"), "time", q.Get("time"))
	if id, err := strconv.Atoi(q.Get("ratingKey")); err == nil {
		if m := s.item(r.Context(), id); m != nil {
			t, _ := strconv.ParseInt(q.Get("time"), 10, 64)
			d, _ := strconv.ParseInt(q.Get("duration"), 10, 64)
			if d == 0 && m.Info() != nil {
				d = m.Info().DurationMs
			}
			// The last report ends the play: count it first, so that it is
			// watched and then stopped.
			stopped := q.Get("state") == "stopped"
			if !stopped {
				s.sessions.timeline(r, m)
			}
			if s.Watch != nil && s.Watch.Progress(viewer(r.Context()), id, t, d, s.creditsStart(r.Context(), m), q.Get("state")) {
				s.noteWatched(r, id, t)
			}
			if stopped {
				s.sessions.timeline(r, m)
				s.endPlays(clientKey(r), id, t)
			}
			s.prepareNext(r, m, q.Get("state"), t, d)
		}
	}
	writeNode(w, r, Container(A("size", 0)))
}

// decision answers how a client should play an item. Direct play when the
// client can take the file as is; otherwise a DASH or HLS stream, copied, or
// converted where the client needs it (plan; never with Direct play only).
func (s *Server) decision(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	logPlaybackParams("decision", q)
	m := s.movieFromRef(r.Context(), q.Get("path"))
	if m == nil {
		http.Error(w, "unknown item", http.StatusBadRequest)
		return
	}
	if !s.ensureResolved(w, r, m) {
		return
	}
	// directPlay=1 allows direct play; it does not demand it. An app that
	// asks for less than the file (a lower quality picked in Plex for Mac,
	// which asks again with directPlay=1) or declared a limit the file
	// breaks gets a conversion, as from PMS; answering direct play would
	// have it go on reading the original. Not direct playing, another
	// release may fit the player better than converting this one (swap.go).
	// With direct play only, an app allowed to direct play does, whatever
	// its limits say, as before; one that is not may get a direct stream.
	var p playPlan
	refused := s.conversionRefused(r, m)
	keepDirect := s.directPlayOnly() && q.Get("directPlay") == "1"
	if !refused && !keepDirect && (q.Get("directPlay") != "1" || s.plan(r, m).why != "") {
		m, p = s.forClient(r, m)
	}
	direct := q.Get("directPlay") == "1" && p.why == ""
	s.playStarting(r.Context(), m, true)
	c := s.itemContainer(m)
	rs := q.Get("X-Plex-Session-Identifier")
	if rs == "" {
		rs = q.Get("session")
	}
	if rs != "" {
		c.Set("resourceSession", rs)
	}
	// Replace the list-view Media with the decided one; keep tags and images.
	video := s.movieNode(r.Context(), m, false)
	kept := video.Children[:0]
	for _, ch := range video.Children {
		if ch.Tag != "Media" {
			kept = append(kept, ch)
		}
	}
	video.Children = kept
	media := s.mediaFor(r.Context(), m, true)
	media.Set("selected", true)
	part := media.Children[0]
	part.Set("selected", true).Set("bitrate", m.Info().BitrateK)
	if vs := m.Info().Video(); vs != nil {
		part.Set("width", vs.Width).Set("height", vs.Height)
	}
	for _, st := range part.Children {
		if xmlValue(attr(st, "streamType")) == "2" {
			st.Set("bitrateMode", "cbr")
		}
	}

	mode := ModeDASH
	switch {
	case direct:
		mode = ModeDirectPlay
	case q.Get("protocol") == "hls":
		mode = ModeHLS
	case q.Get("protocol") == "http":
		mode = ModeHTTP
	}
	if mode != ModeDirectPlay && p.why != "" {
		mode = ModeConvert
	}
	s.logPlay(r, m, string(mode), &p)
	s.sessions.touch(r, m, func(ss *Session) { ss.Mode = mode })

	if !direct && (refused || s.planRefused(r, p)) {
		if !refused {
			why := p.why
			if why == "" {
				why = "the app cannot play the sound (" + p.audio.Codec + ")"
			}
			slog.Info("direct play only: refused a conversion", "title", m.DisplayTitle(), "why", why)
		}
		// What PMS answers when its transcoder is unavailable.
		c.Set("generalDecisionCode", 2000).Set("generalDecisionText", "Neither direct play nor conversion is available.").
			Set("directPlayDecisionCode", 3000).Set("directPlayDecisionText", "App cannot direct play this item. Direct play is disabled.").
			Set("transcodeDecisionCode", 4005).Set("transcodeDecisionText", "This server is set to direct play only.")
		writeNode(w, r, c)
		return
	}
	if direct {
		c.Set("generalDecisionCode", 1000).Set("generalDecisionText", "Direct play OK.").
			Set("directPlayDecisionCode", 1000).Set("directPlayDecisionText", "Direct play OK.")
		part.Set("decision", "directplay")
		// The picked subtitle's row says how it is delivered, as PMS 1.42
		// does (Ether's capture): subtitles=none, the player draws it from
		// the file (decision="ignore"); sidecar, Plex Web reads it from
		// /subtitles/:/transcode/universal/start (location="sidecar-subs").
		mode := strings.ToLower(q.Get("subtitles"))
		for _, st := range part.Children {
			if attr(st, "streamType") != 3 || attr(st, "selected") != true {
				continue
			}
			switch mode {
			case "none":
				st.Set("decision", "ignore")
			case "sidecar":
				st.Set("location", "sidecar-subs")
			}
		}
	} else {
		c.Set("generalDecisionCode", 1001).Set("generalDecisionText", "Direct play not available; Conversion OK.").
			Set("directPlayDecisionCode", 3000).Set("directPlayDecisionText", "App cannot direct play this item. Direct play is disabled.").
			Set("transcodeDecisionCode", 1001).Set("transcodeDecisionText", "Direct play not available; Conversion OK.")
		protocol, container, location := "dash", "mp4", "segments-"
		switch q.Get("protocol") {
		case "hls":
			protocol, container, location = "hls", "mpegts", "segments-av"
		case "http":
			protocol, container, location = "http", "mkv", "direct"
		}
		if protocol == "http" {
			// Plex desktop apps' Matroska stream: container mkv and no
			// protocol, as PMS answers; the app then asks /start for it.
			media.Set("container", container).Set("optimizedForStreaming", true)
			part.Set("container", container).Set("optimizedForStreaming", true).Set("decision", "transcode")
		} else {
			media.Set("container", container).Set("protocol", protocol).Set("optimizedForStreaming", true)
			part.Set("container", container).Set("protocol", protocol).Set("optimizedForStreaming", true).Set("decision", "transcode")
		}
		audio, as := p.out.Audio, p.audio
		if audio.Convert {
			media.Set("audioCodec", plexCodec(as.Codec)).Set("audioChannels", as.Channels)
		}
		vo := p.video
		if p.why != "" {
			c.Set("transcodeDecisionText", "Direct play not available; Conversion OK.")
			k := p.out.Video.BitrateK
			media.Set("videoCodec", "h264").Set("videoProfile", "high").Set("width", vo.Width).Set("height", vo.Height).
				Set("videoResolution", resolutionLabel(vo.Width, vo.Height)).Set("bitrate", k)
			part.Set("bitrate", k).Set("width", vo.Width).Set("height", vo.Height)
		}
		burning := p.out.Video.Burn != nil
		inFile, textInFile := s.textSubInFile(r.Context(), m)
		anyInFile, subInFile := s.subInFile(r.Context(), m)
		if textInFile && !inFile.forced && protocol != "http" && !hasDownloaded(m, inFile.lang) {
			s.startLanguage(m, inFile.lang) // ready when the player asks for the key
		}
		for _, st := range part.Children {
			st.Set("decision", "copy")
			if attr(st, "streamType") == 3 {
				switch {
				case attr(st, "selected") == true && burning:
					st.Set("decision", "burn")
				case attr(st, "index") == nil:
					st.Set("location", "sidecar") // fetched by its key, as PMS says
				case subInFile && attr(st, "id") == anyInFile.id && protocol == "http":
					// Copied into the Matroska stream (startMatroska).
					format := subFormat(plexCodec(anyInFile.codec))
					if strings.EqualFold(anyInFile.codec, "mov_text") {
						format = "srt" // converted on the way in (CopySubToSRT)
					}
					st.Set("location", "segments-av").Set("format", format)
					if !isAndroid(r) {
						// Plex for Android turns a missing index into -1,
						// which its player takes as subtitles off (Ether
						// #191); others keep the index off, as PMS does.
						st.Unset("index")
					}
				case textInFile && attr(st, "id") == inFile.id:
					// The file's own text track, as PMS gives it to HLS and
					// DASH players (Plex for Roku): fetched by a key, which
					// embeddedSubFile answers. Without one nothing showed.
					st.Set("location", "sidecar").Set("key", embeddedSubKey(m, inFile)).Set("format", subFormat(inFile.codec))
					st.Unset("index")
				}
				continue
			}
			if audio.Convert && attr(st, "streamType") == 2 && attr(st, "index") == as.Index {
				st.Set("decision", "transcode").Set("codec", plexCodec(as.Codec)).Set("channels", as.Channels).Set("samplingRate", as.SampleRate)
			}
			if p.why != "" && attr(st, "streamType") == 1 {
				st.Set("decision", "transcode").Set("codec", "h264").Set("profile", "high").Set("width", vo.Width).
					Set("height", vo.Height).Set("bitDepth", 8).Set("bitrate", p.out.Video.BitrateK)
			}
			if protocol == "hls" || protocol == "http" {
				st.Set("location", location)
				continue
			}
			switch xmlValue(attr(st, "streamType")) {
			case "1":
				st.Set("location", location+"video")
			case "2":
				st.Set("location", location+"audio")
			}
		}
	}
	writeNode(w, r, c.Add(video.Add(media)))
}

func attr(n *Node, key string) any {
	for _, a := range n.Attrs {
		if a.Key == key {
			return a.Value
		}
	}
	return nil
}

// codecsString builds the RFC 6381 codecs string DASH players need, e.g.
// avc1.64001f for H.264 High level 3.1.
func codecsString(st *catalog.Stream) string {
	switch st.Codec {
	case "h264":
		profile := map[string]string{"high": "64", "main": "4d", "baseline": "42", "constrained baseline": "42"}[st.Profile]
		if profile == "" {
			profile = "64"
		}
		return fmt.Sprintf("avc1.%s00%02x", profile, st.Level)
	case "hevc":
		return "hvc1.1.6.L120.90"
	case "aac":
		return "mp4a.40.2"
	case "ac3":
		return "ac-3"
	case "eac3":
		return "ec-3"
	}
	return st.Codec
}

func (s *Server) startMPD(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	m := s.movieFromRef(r.Context(), q.Get("path"))
	session := q.Get("session")
	if m == nil || session == "" {
		http.Error(w, "missing path or session", http.StatusBadRequest)
		return
	}
	if !s.ensureResolved(w, r, m) {
		return
	}
	logPlaybackParams("start.mpd", q)
	if s.conversionRefused(r, m) {
		http.Error(w, "this server is set to direct play only", http.StatusForbidden)
		return
	}
	m, p := s.forClient(r, m)
	if s.planRefused(r, p) {
		http.Error(w, "this server is set to direct play only", http.StatusForbidden)
		return
	}
	as := p.audio
	if m.Info().Video() == nil || as == nil {
		http.Error(w, "item needs one video and one audio stream", http.StatusUnprocessableEntity)
		return
	}
	vs := &p.video
	offset, _ := strconv.ParseFloat(q.Get("offset"), 64)
	s.sessions.touch(r, m, func(ss *Session) {
		ss.Mode, ss.AudioOut, ss.VideoOut = modeOf(p, ModeDASH), audioOut(p.out.Audio), videoOut(p)
		ss.Burn = p.out.Video.Burn != nil
	})
	s.sessions.bindTranscode(r, session, m)
	if err := s.Streams.Start(session, m.Source(), p.out, offset); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	dur := fmt.Sprintf("PT%.3fS", float64(m.Info().DurationMs)/1000)
	id := html.EscapeString(url.PathEscape(session)) // the client chose it
	tmpl := fmt.Sprintf(`<SegmentTemplate timescale="1" duration="%d" initialization="session/%s/$RepresentationID$/header" media="session/%s/$RepresentationID$/$Number$.m4s" startNumber="%d"></SegmentTemplate>`,
		stream.SegmentSeconds, id, id, int(offset)/stream.SegmentSeconds)
	var b strings.Builder
	fmt.Fprintf(&b, `<?xml version="1.0" encoding="utf-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" profiles="urn:mpeg:dash:profile:isoff-live:2011" type="static" mediaPresentationDuration="%s" maxSegmentDuration="PT%dS" minBufferTime="PT%dS">
	<Period start="PT0S" id="0" duration="%s">
		<AdaptationSet segmentAlignment="true">
			%s
			<Representation id="0" mimeType="video/mp4" codecs="%s" bandwidth="%d" width="%d" height="%d"></Representation>
		</AdaptationSet>
		<AdaptationSet segmentAlignment="true">
			%s
			<Representation id="1" mimeType="audio/mp4" codecs="%s" bandwidth="0" audioSamplingRate="%d">
				<AudioChannelConfiguration schemeIdUri="urn:mpeg:dash:23003:3:audio_channel_configuration:2011" value="%d"/>
			</Representation>
		</AdaptationSet>
	</Period>
</MPD>
`, dur, stream.SegmentSeconds, stream.SegmentSeconds, dur, tmpl, codecsString(vs), bandwidthK(p, m)*1000,
		vs.Width, vs.Height, tmpl, codecsString(as), as.SampleRate, as.Channels)
	w.Header().Set("Content-Type", "application/dash+xml")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write([]byte(b.String()))
}

func (s *Server) segment(w http.ResponseWriter, r *http.Request) {
	session := r.PathValue("session")
	switch r.PathValue("rep") {
	case "base":
		s.hlsPath(w, r, session, r.PathValue("seg"))
		return
	case "subs":
		s.hlsSubPath(w, r, session, r.PathValue("seg"))
		return
	}
	rep, err := strconv.Atoi(r.PathValue("rep"))
	if err != nil || rep < 0 || rep > 1 {
		http.NotFound(w, r)
		return
	}
	seg := r.PathValue("seg")
	var path string
	if seg == "header" {
		path, err = s.Streams.Header(r.Context(), session, rep)
	} else {
		n, convErr := strconv.Atoi(strings.TrimSuffix(seg, ".m4s"))
		if convErr != nil {
			http.NotFound(w, r)
			return
		}
		path, err = s.Streams.Segment(r.Context(), session, rep, n)
	}
	if errors.Is(err, stream.ErrNoSession) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		slog.Warn("segment unavailable", "session", session, "rep", rep, "seg", seg, "err", err)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if rep == 0 {
		w.Header().Set("Content-Type", "video/mp4")
	} else {
		w.Header().Set("Content-Type", "audio/mp4")
	}
	http.ServeFile(s.countSegment(w, session), r, path)
}

// pingTranscode is what a paused player sends so its session is kept.
func (s *Server) pingTranscode(w http.ResponseWriter, r *http.Request) {
	if id := r.URL.Query().Get("session"); id != "" {
		s.Streams.Touch(id)
		s.HLS.Touch(id)
	}
	empty(w, r)
}

func (s *Server) stopTranscode(w http.ResponseWriter, r *http.Request) {
	if id := r.URL.Query().Get("session"); id != "" {
		s.Streams.Stop(id)
		s.HLS.Stop(id)
		s.stopMatroska(id)
		s.sessions.stopTranscode(id)
	}
	writeNode(w, r, Container(A("size", 0)))
}

// logPlaybackParams logs what a client asked for, minus identity and token.
func logPlaybackParams(endpoint string, q map[string][]string) {
	var parts []string
	for _, k := range []string{"protocol", "directPlay", "directStream", "directStreamAudio", "offset", "videoQuality", "maxVideoBitrate", "videoResolution", "subtitles"} {
		if v, ok := q[k]; ok {
			parts = append(parts, k+"="+v[0])
		}
	}
	slog.Debug("playback request", "endpoint", endpoint, "params", strings.Join(parts, " "))
}

// tokenQuery carries the viewer's token into playlist URLs. hls.js requests
// child playlists and segments by relative URL, which drops the query string
// the token arrived in, so without it every segment would be refused.
func tokenQuery(r *http.Request) string {
	if t := token(r); t != "" {
		return "?X-Plex-Token=" + url.QueryEscape(t)
	}
	return ""
}

// startM3U8 opens an HLS session and returns the master playlist.
func (s *Server) startM3U8(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	logPlaybackParams("start.m3u8", q)
	m := s.movieFromRef(r.Context(), q.Get("path"))
	session := q.Get("session")
	if m == nil || session == "" {
		http.Error(w, "missing path or session", http.StatusBadRequest)
		return
	}
	if !s.ensureResolved(w, r, m) {
		return
	}
	if s.conversionRefused(r, m) {
		http.Error(w, "this server is set to direct play only", http.StatusForbidden)
		return
	}
	m, p := s.forClient(r, m)
	if s.planRefused(r, p) {
		http.Error(w, "this server is set to direct play only", http.StatusForbidden)
		return
	}
	as := p.audio
	if m.Info().Video() == nil || as == nil {
		http.Error(w, "item needs one video and one audio stream", http.StatusUnprocessableEntity)
		return
	}
	vs := &p.video
	s.sessions.touch(r, m, func(ss *Session) {
		ss.Mode, ss.AudioOut, ss.VideoOut = modeOf(p, ModeHLS), audioOut(p.out.Audio), videoOut(p)
		ss.Burn = p.out.Video.Burn != nil
	})
	s.sessions.bindTranscode(r, session, m)
	media, group := "", ""
	if t, ok := s.textRendition(r, m, p, session); ok {
		media, group = renditionTag(t, session, tokenQuery(r)), `,SUBTITLES="subs"`
		if !t.external && stream.TeeableSubtitle(t.codec) {
			p.out.TeeSub = t.st.Index
		}
	}
	if err := s.HLS.Open(r.Context(), session, m.Source(), p.out, float64(m.Info().DurationMs)/1000); err != nil {
		slog.Warn("hls open failed", "session", session, "err", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = fmt.Fprintf(w, "#EXTM3U\n%s#EXT-X-STREAM-INF:PROGRAM-ID=1,BANDWIDTH=%d,RESOLUTION=%dx%d,CODECS=\"%s,%s\"%s\nsession/%s/base/index.m3u8%s\n",
		media, bandwidthK(p, m)*1000, vs.Width, vs.Height, codecsString(vs), codecsString(as), group, url.PathEscape(session), tokenQuery(r))
}

// bandwidthK is the stream's bitrate as playlists announce it.
func bandwidthK(p playPlan, m *catalog.Movie) int {
	if p.why != "" {
		return p.out.Video.BitrateK + 384
	}
	return m.Info().BitrateK
}

func modeOf(p playPlan, copied string) string {
	if p.why != "" {
		return ModeConvert
	}
	return copied
}

// hlsPath serves session/<id>/base/index.m3u8 and session/<id>/base/<n>.ts.
func (s *Server) hlsPath(w http.ResponseWriter, r *http.Request, session, name string) {
	if name == "index.m3u8" {
		segs, err := s.HLS.SessionSegments(session)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		playlist := stream.Playlist(segs)
		if tq := tokenQuery(r); tq != "" {
			playlist = strings.ReplaceAll(playlist, ".ts\n", ".ts"+tq+"\n")
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte(playlist))
		return
	}
	n, err := strconv.Atoi(strings.TrimSuffix(name, ".ts"))
	if err != nil || !strings.HasSuffix(name, ".ts") {
		http.NotFound(w, r)
		return
	}
	path, err := s.HLS.Segment(r.Context(), session, n)
	if errors.Is(err, stream.ErrNoSession) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		slog.Warn("hls segment unavailable", "session", session, "segment", n, "err", err)
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "video/mp2t")
	http.ServeFile(s.countSegment(w, session), r, path)
}

// countSegment counts a segment's bytes towards its transcode session.
func (s *Server) countSegment(w http.ResponseWriter, session string) http.ResponseWriter {
	return &countingWriter{ResponseWriter: stallGuard(w, stalledSegment), add: func(n int64) { s.sessions.addBytes("", session, n) }}
}

// ensureResolved resolves a remote movie that has no stream yet; on failure
// it answers the request and returns false.
func (s *Server) ensureResolved(w http.ResponseWriter, r *http.Request, m *catalog.Movie) bool {
	if !mayWatch(r.Context(), m) {
		http.Error(w, "not shared with you", http.StatusForbidden)
		return false
	}
	if !s.needsResolve(r, m) {
		if m.Remote() && m.StreamURL() == "" && s.Resolve == nil {
			http.Error(w, "no resolver configured", http.StatusServiceUnavailable)
			return false
		}
		return true
	}
	if err := s.Resolve(r.Context(), m); err != nil {
		slog.Warn("resolve failed", "movie", m.Title, "err", err)
		http.Error(w, "no playable release (see Activity on the server's web page)", http.StatusServiceUnavailable)
		return false
	}
	return true
}
