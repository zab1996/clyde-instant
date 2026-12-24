package pms

import (
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// playLogEvery is how often the same player, title and way of playing is
// described again (seeking and resuming ask again).
const playLogEvery = 10 * time.Minute

// logPlay describes a play in one line: the player and what it asked for,
// the file, and what the server does with it (and why). p is nil when the
// app reads the file itself.
func (s *Server) logPlay(r *http.Request, m *catalog.Movie, mode string, p *playPlan) {
	key := clientKey(r) + "|" + strconv.Itoa(m.ID) + "|" + mode
	s.mu.Lock()
	if s.playLogged == nil {
		s.playLogged = recent{}
	}
	due := s.playLogged.due(key, playLogEvery)
	s.mu.Unlock()
	if !due {
		return
	}
	q := r.URL.Query()
	args := []any{"title", m.DisplayTitle(), "mode", mode}
	if p != nil && p.why != "" {
		args = append(args, "why", p.why, "to", videoOut(*p), "encoder", p.out.Video.Encoder,
			"gpu_decode", p.out.Video.HWDecode && p.out.Video.Burn == nil, "hdr_to_sdr", p.out.Video.Tonemap, "subtitles_drawn_in", p.out.Video.Burn != nil)
	}
	if p != nil && p.out.Audio.Convert && p.audio != nil {
		args = append(args, "sound_to", fmt.Sprintf("%s %dch", p.audio.Codec, p.audio.Channels))
	}
	args = append(args,
		"client", plexParam(r, "X-Plex-Product"), "client_version", plexParam(r, "X-Plex-Version"),
		"platform", strings.TrimSpace(plexParam(r, "X-Plex-Platform")+" "+plexParam(r, "X-Plex-Platform-Version")),
		"device", plexParam(r, "X-Plex-Device"), "profile", plexParam(r, "X-Plex-Client-Profile-Name"),
		"screen", plexParam(r, "X-Plex-Device-Screen-Resolution"), "class", string(ClientClass(r.Context())),
		"away", Away(r.Context()))
	if v := q.Get("maxVideoBitrate"); v != "" {
		args = append(args, "asked_max_kbps", v)
	}
	if v := q.Get("videoResolution"); v != "" {
		args = append(args, "asked_resolution", v)
	}
	for _, k := range []string{"directPlay", "directStream", "directStreamAudio", "protocol", "subtitles"} {
		if v := q.Get(k); v != "" {
			args = append(args, "asked_"+k, v)
		}
	}
	if extra := plexParam(r, "X-Plex-Client-Profile-Extra"); extra != "" {
		// What the app declared it can play (or converts to); the limits
		// decide conversions. Long: cut.
		if len(extra) > 600 {
			extra = extra[:600] + "…"
		}
		args = append(args, "app_profile_extra", extra)
	} else {
		args = append(args, "app_profile_extra", "none")
	}
	args = append(args, fileAttrs(m)...)
	slog.Info("playback", args...)
}

// fileAttrs describe the file being played.
func fileAttrs(m *catalog.Movie) []any {
	info := m.Info()
	release, provider := m.Origin()
	args := []any{"release", release, "provider", provider}
	if info == nil || info.Placeholder {
		return append(args, "file", "not probed yet")
	}
	args = append(args, "container", info.Container, "size_mb", info.Size>>20, "kbps", info.BitrateK)
	var audio, subs []string
	for _, st := range info.Streams {
		switch st.Type {
		case 1:
			v := fmt.Sprintf("%s %s %dx%d %d-bit %.3gfps", st.Codec, st.Profile, st.Width, st.Height, st.BitDepth, st.FrameRate)
			switch st.ColorTrc {
			case "smpte2084":
				v += " HDR10/PQ"
			case "arib-std-b67":
				v += " HLG"
			}
			args = append(args, "video", v)
		case 2:
			audio = append(audio, fmt.Sprintf("%s %dch %s", st.Codec, st.Channels, st.Language))
		case 3:
			subs = append(subs, st.Codec+" "+st.Language)
		}
	}
	args = append(args, "audio", strings.Join(audio, ", "))
	if len(subs) > 0 {
		args = append(args, "subtitles_in_file", strings.Join(subs, ", "))
	}
	return args
}
