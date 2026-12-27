package pms

import (
	"context"
	"regexp"
	"strings"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
	"github.com/zab1996/clyde-instant/internal/lang"
)

// A viewer's pick of a subtitle or a sound track is remembered by what the
// track is (language, downloaded or the file's own, SDH, forced), not by its
// number. Numbers are positions in one release's track list: picked on the
// Roku playing one release, English was the fifth track; the Mac played
// another release of the same film, where the fifth track was Arabic.

// trackPick is what the viewer picked.
type trackPick struct {
	off          bool // subtitles turned off
	lang         string
	external     bool // a downloaded subtitle, not the file's own
	hi, forced   bool
	codec, title string
	channels     int
}

// subTrack is a subtitle a title offers: the file's own (st) or a downloaded
// one (position k in Sidecars()).
type subTrack struct {
	id           int
	lang         string
	external     bool
	k            int
	st           *catalog.Stream
	hi, forced   bool
	codec, title string
}

var (
	forcedTrack = regexp.MustCompile(`(?i)forced`)
	hiTrack     = regexp.MustCompile(`(?i)\b(sdh|hi|cc|hoh)\b|hearing`)
)

// subFlags reports a subtitle track for the hearing impaired (SDH) and a
// forced one, as the file flags it or its name says.
func subFlags(st catalog.Stream) (hi, forced bool) {
	return st.HearingImpaired || hiTrack.MatchString(st.Title), st.Forced || forcedTrack.MatchString(st.Title)
}

// listsSubLanguage reports whether the file's own subtitle tracks in code
// are listed: those in a language the settings want, and those that do not
// say their language.
func (s *Server) listsSubLanguage(code string) bool {
	if code == "" || code == "und" || s.SubtitleLanguages == nil {
		return true
	}
	want := s.SubtitleLanguages()
	if len(want) == 0 {
		return true
	}
	for _, w := range want {
		if lang.Same(w, code) {
			return true
		}
	}
	return false
}

// subTracks are the subtitles listed for m, as mediaNode and
// dropUnlistedSubs leave them; all also gives the ones not listed.
func (s *Server) subTracks(ctx context.Context, m *catalog.Movie, all bool) []subTrack {
	var out []subTrack
	if mi := m.Info(); mi != nil && !mi.Placeholder {
		for i := range mi.Streams {
			st := &mi.Streams[i]
			if st.Type != 3 {
				continue
			}
			if !all && ((s.hidesImageSubs(ctx) && compat.ImageSubtitle(st.Codec)) || !s.listsSubLanguage(st.Language)) {
				continue
			}
			hi, forced := subFlags(*st)
			out = append(out, subTrack{id: childID(m, i+1), lang: st.Language, st: st, codec: st.Codec, title: st.Title,
				hi: hi, forced: forced})
		}
	}
	for k, sc := range m.Sidecars() {
		if k >= maxSidecars {
			break
		}
		out = append(out, subTrack{id: childID(m, sidecarBase+k), lang: sc.Language, external: true, k: k,
			hi: sc.HI, codec: "srt", title: sc.Provider})
	}
	return out
}

func sameLanguage(a, b string) bool {
	if a == "und" {
		a = ""
	}
	if b == "und" {
		b = ""
	}
	return a == b || lang.Same(a, b)
}

// subPick describes subtitle stream id of m (0: off).
func (s *Server) subPick(ctx context.Context, m *catalog.Movie, id int) (trackPick, bool) {
	if id == 0 {
		return trackPick{off: true}, true
	}
	for _, t := range s.subTracks(ctx, m, true) {
		if t.id == id {
			return trackPick{lang: t.lang, external: t.external, hi: t.hi, forced: t.forced, codec: t.codec, title: t.title}, true
		}
	}
	return trackPick{}, false
}

// matchSub finds the listed subtitle of m that best matches p: same
// language and forced or not; then downloaded or the file's own, SDH,
// format and name as picked.
func (s *Server) matchSub(ctx context.Context, m *catalog.Movie, p trackPick) (subTrack, bool) {
	best, bestScore := subTrack{}, -1
	for _, t := range s.subTracks(ctx, m, false) {
		if !sameLanguage(t.lang, p.lang) || t.forced != p.forced {
			continue
		}
		score := 0
		if t.external == p.external {
			score += 4
		}
		if t.hi == p.hi {
			score += 2
		}
		if strings.EqualFold(t.codec, p.codec) {
			score++
		}
		if t.title == p.title {
			score++
		}
		if score > bestScore {
			best, bestScore = t, score
		}
	}
	return best, bestScore >= 0
}

// audioPick describes sound track id of m.
func audioPick(m *catalog.Movie, id int) (trackPick, bool) {
	mi := m.Info()
	if mi == nil {
		return trackPick{}, false
	}
	for i, st := range mi.Streams {
		if st.Type == 2 && childID(m, i+1) == id {
			return trackPick{lang: st.Language, codec: st.Codec, title: st.Title, channels: st.Channels}, true
		}
	}
	return trackPick{}, false
}

// matchAudio finds the sound track of m that best matches p: same language,
// then format, channels and name.
func matchAudio(m *catalog.Movie, p trackPick) *catalog.Stream {
	mi := m.Info()
	if mi == nil {
		return nil
	}
	var best *catalog.Stream
	bestScore := -1
	for i := range mi.Streams {
		st := &mi.Streams[i]
		if st.Type != 2 || !sameLanguage(st.Language, p.lang) {
			continue
		}
		score := 0
		if strings.EqualFold(st.Codec, p.codec) {
			score += 2
		}
		if st.Channels == p.channels {
			score += 2
		}
		if st.Title == p.title {
			score++
		}
		if score > bestScore {
			best, bestScore = st, score
		}
	}
	return best
}

// chosenSub is the subtitle that plays for the viewer: the one they picked
// (or none), else a downloaded one the settings turned on, else the file's
// own track in the language the settings turn on (see embeddedSub).
func (s *Server) chosenSub(ctx context.Context, m *catalog.Movie) (subTrack, bool) {
	s.mu.Lock()
	p, picked := s.subChoices[choiceKey{viewer(ctx), m.ID}]
	s.mu.Unlock()
	if picked {
		if p.off {
			return subTrack{}, false
		}
		if t, ok := s.matchSub(ctx, m, p); ok {
			return t, true
		}
		// Not in this release: as if nothing was picked.
	}
	tracks := s.subTracks(ctx, m, false)
	scs := m.Sidecars()
	for _, t := range tracks {
		if t.external && scs[t.k].Selected {
			return t, true
		}
	}
	return s.embeddedSub(ctx, m, tracks)
}

// embeddedSub is the file's own subtitle track turned on when no downloaded
// one is and the settings want subtitles for this audio (SubtitleOn): the
// first track in that language that is not just a "forced" one. Before,
// only downloaded subtitles were ever turned on, so a file with English
// subtitles of its own (and nothing downloaded) played without any.
func (s *Server) embeddedSub(ctx context.Context, m *catalog.Movie, tracks []subTrack) (subTrack, bool) {
	if s.SubtitleOn == nil || m.Info() == nil {
		return subTrack{}, false
	}
	audio := ""
	if as := s.audioTrack(ctx, m); as != nil {
		audio = as.Language
	}
	want := s.SubtitleOn(ctx, audio)
	if want == "" {
		// No subtitles for this audio: the file's "forced" track in the
		// audio's language still is, for the lines in other languages
		// (signs, foreign dialogue), as PMS turns it on.
		if s.ForcedSubtitles == nil || !s.ForcedSubtitles() || audio == "" || audio == "und" {
			return subTrack{}, false
		}
		for _, t := range tracks {
			// A picture one only for players that draw it themselves: for
			// Plex for Roku or a browser it would mean converting the
			// whole film to draw a few signs in.
			if !t.external && t.forced && sameLanguage(t.lang, audio) && (!compat.ImageSubtitle(t.codec) || s.drawsImageSubs(ctx)) {
				return t, true
			}
		}
		return subTrack{}, false
	}
	for _, t := range tracks {
		if !t.external && !t.forced && lang.Same(t.lang, want) {
			return t, true
		}
	}
	return subTrack{}, false
}

// dropUnlistedSubs takes out of media the file's own subtitle tracks in
// languages the settings do not want.
func (s *Server) dropUnlistedSubs(media *Node) {
	for _, part := range media.Children {
		kept := part.Children[:0]
		for _, st := range part.Children {
			if attr(st, "streamType") == 3 && attr(st, "index") != nil {
				code, _ := attr(st, "languageCode").(string)
				if !s.listsSubLanguage(code) {
					continue
				}
			}
			kept = append(kept, st)
		}
		part.Children = kept
	}
}
