package pms

import (
	"context"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
	"github.com/zab1996/clyde-instant/internal/stream"
)

// The sound track of a repackaged stream, which carries only one. Clients that
// play the file itself choose among its tracks on their own.

// defaultAudio is the track played when the viewer did not pick one.
func (s *Server) defaultAudio(ctx context.Context, m *catalog.Movie) *catalog.Stream {
	mi := m.Info()
	if mi == nil {
		return nil
	}
	if s.AudioLanguage == nil {
		return mi.AudioFor(m.OriginalLanguage)
	}
	return mi.AudioFor(s.AudioLanguage(ctx), m.OriginalLanguage)
}

// audioTrack is the track the viewer picked, else the default one.
func (s *Server) audioTrack(ctx context.Context, m *catalog.Movie) *catalog.Stream {
	s.mu.Lock()
	id, ok := s.audChoices[choiceKey{viewer(ctx), m.ID}]
	s.mu.Unlock()
	if mi := m.Info(); ok && mi != nil {
		for i := range mi.Streams {
			if mi.Streams[i].Type == 2 && childID(m, i+1) == id {
				return &mi.Streams[i]
			}
		}
	}
	return s.defaultAudio(ctx, m)
}

// sound is how the track goes into a repackaged stream, and the track as the
// client gets it.
func (s *Server) sound(ctx context.Context, m *catalog.Movie) (stream.Audio, *catalog.Stream) {
	as := s.audioTrack(ctx, m)
	if as == nil {
		return stream.Audio{}, nil
	}
	a := stream.Audio{Index: as.Index, Channels: as.Channels}
	if ClientClass(ctx) != compat.Browser || !s.convertBrowserAudio() || compat.BrowserAudio(as.Codec) {
		return a, as
	}
	a.Convert = true
	out := *as
	out.Codec, out.Profile, out.SampleRate = "aac", "", 48000
	out.Channels = min(max(as.Channels, 1), stream.MaxChannels)
	return a, &out
}

// withAudio marks the track the viewer gets as the selected one: the one they
// picked, else the first in their Version's language, else the original
// language (see audioTrack). Apps play the selected track; without this they
// got the file's first one, often another country's dub in a MULTi release.
func (s *Server) withAudio(ctx context.Context, m *catalog.Movie, media *Node) *Node {
	as := s.audioTrack(ctx, m)
	if as == nil || m.Info().Placeholder { // nothing is claimed before the file is known
		return media
	}
	media.Set("audioCodec", as.Codec).Set("audioChannels", as.Channels)
	for _, part := range media.Children {
		for _, st := range part.Children {
			if attr(st, "streamType") == 2 {
				st.Set("selected", attr(st, "index") == as.Index)
			}
		}
	}
	return media
}
