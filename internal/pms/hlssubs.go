package pms

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
	"github.com/zab1996/clyde-instant/internal/lang"
	"github.com/zab1996/clyde-instant/internal/stream"
	"github.com/zab1996/clyde-instant/internal/subtitles"
)

// HLS subtitle renditions. Apple's players (iPhone, iPad, Apple TV) and
// Android ones on an HLS stream show a text subtitle only from a WebVTT
// rendition in the HLS stream itself, not from a sidecar key (Ether #618:
// FireTV listed the track selected and no cues ever came). The picked text
// subtitle, downloaded or the file's own, is offered as one, cut along the
// video's segments. The file's own track is written out by the segmenter
// itself as it reads past it (stream.Output.TeeSub, as Ether tees it).

// hlsSub is the subtitle a session's rendition carries.
type hlsSub struct {
	m *catalog.Movie
	t subTrack
}

const maxHLSSubs = 500

// hlsSubSegmentWait bounds a subtitle segment's wait for the subtitle; an
// empty segment is answered after it, so the picture goes on.
const hlsSubSegmentWait = 20 * time.Second

// wantsTextRendition: players that take subtitles in the HLS stream (Ether's
// plexTextRenditions: iOS, tvOS, Android).
func wantsTextRendition(r *http.Request) bool {
	switch strings.ToLower(plexParam(r, "X-Plex-Platform")) {
	case "ios", "tvos", "android":
		return true
	}
	return strings.Contains(strings.ToLower(plexParam(r, "X-Plex-Product")), "android")
}

// textRendition is the subtitle to offer in session's HLS stream, if any.
func (s *Server) textRendition(r *http.Request, m *catalog.Movie, p playPlan, session string) (subTrack, bool) {
	if !wantsTextRendition(r) || p.out.Video.Burn != nil {
		return subTrack{}, false
	}
	t, on := s.chosenSub(r.Context(), m)
	if !on || (!t.external && (t.st == nil || compat.ImageSubtitle(t.codec))) {
		return subTrack{}, false
	}
	s.mu.Lock()
	if s.hlsSubs == nil || len(s.hlsSubs) >= maxHLSSubs {
		s.hlsSubs = map[string]hlsSub{}
	}
	s.hlsSubs[session] = hlsSub{m, t}
	s.mu.Unlock()
	return t, true
}

// renditionTag is the master playlist's EXT-X-MEDIA line for t.
func renditionTag(t subTrack, session, tokenQuery string) string {
	name, code := languageName(t.lang), t.lang
	if l, ok := lang.Find(t.lang); ok {
		name, code = l.Name, l.Code1
	}
	if name == "" {
		name = "Subtitles"
	}
	forced := "NO"
	if t.forced {
		forced = "YES"
	}
	clean := strings.NewReplacer(`"`, "'", "\r", " ", "\n", " ").Replace
	return fmt.Sprintf("#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID=\"subs\",NAME=\"%s\",LANGUAGE=\"%s\",DEFAULT=YES,AUTOSELECT=YES,FORCED=%s,URI=\"session/%s/subs/index.m3u8%s\"\n",
		clean(name), clean(code), forced, url.PathEscape(session), tokenQuery)
}

// hlsSubPath serves session/<id>/subs/index.m3u8 and session/<id>/subs/<n>.vtt.
func (s *Server) hlsSubPath(w http.ResponseWriter, r *http.Request, session, name string) {
	s.mu.Lock()
	hs, ok := s.hlsSubs[session]
	s.mu.Unlock()
	segs, err := s.HLS.SessionSegments(session)
	if !ok || err != nil {
		http.NotFound(w, r)
		return
	}
	if name == "index.m3u8" {
		playlist := strings.ReplaceAll(stream.Playlist(segs), ".ts\n", ".vtt"+tokenQuery(r)+"\n")
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte(playlist))
		return
	}
	n, err := strconv.Atoi(strings.TrimSuffix(name, ".vtt"))
	if err != nil || !strings.HasSuffix(name, ".vtt") || n < 0 || n >= len(segs) {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), hlsSubSegmentWait)
	defer cancel()
	var srt []byte
	if cues, ok := s.HLS.Cues(ctx, session, n); ok {
		// The file's own track, from the stream as it is made: no download,
		// no second read of the file.
		srt = []byte(cues)
	} else {
		srt, err = s.subData(ctx, hs.m, hs.t)
	}
	if err != nil {
		slog.Info("subtitle segment sent empty: subtitle not ready", "title", hs.m.DisplayTitle(), "lang", hs.t.lang, "segment", n, "err", err)
	}
	seg := segs[n]
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write([]byte(subtitles.VTTSegment(string(srt), seg.Start, seg.Start+seg.Duration)))
}

// subData is a subtitle's SRT: a downloaded one's file, or one of the file's
// own tracks (inFileSub).
func (s *Server) subData(ctx context.Context, m *catalog.Movie, t subTrack) ([]byte, error) {
	if !t.external {
		return s.inFileSub(ctx, m, t)
	}
	scs := m.Sidecars()
	if t.k >= len(scs) {
		return nil, fmt.Errorf("subtitle %d no longer listed", t.k)
	}
	return s.sidecarData(ctx, m, scs[t.k])
}
