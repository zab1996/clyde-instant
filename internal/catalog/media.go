package catalog

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/lang"
)

// Stream is one video, audio or subtitle track of a file.
type Stream struct {
	Index      int
	Type       int // PMS streamType: 1 video, 2 audio, 3 subtitle
	Codec      string
	Profile    string
	Language   string // ISO 639-2, e.g. "eng"
	Title      string
	Width      int
	Height     int
	FrameRate  float64
	BitDepth   int
	ColorTrc   string // video transfer: "smpte2084" (HDR10), "arib-std-b67" (HLG)
	Level      int
	Channels   int
	SampleRate int
	Default    bool
}

// MediaInfo is what Plex clients are told about a file.
type MediaInfo struct {
	Placeholder bool // not probed yet
	Container   string
	DurationMs  int64
	Size        int64
	BitrateK    int
	Streams     []Stream
	Chapters    []Chapter
}

// Chapter is a named section of the file (Matroska/MP4 chapters).
type Chapter struct {
	Title          string
	StartMs, EndMs int64
}

func (m *MediaInfo) Video() *Stream { return m.first(1) }
func (m *MediaInfo) Audio() *Stream { return m.first(2) }

var extraTrack = regexp.MustCompile(`(?i)comment|descri`)

// AudioFor is the track to play for a viewer who wants one of langs, best
// first: the file's first track when its language is one of them or unknown,
// else the first in the best language, else the first track. Releases with
// several dubs often start with another country's.
func (m *MediaInfo) AudioFor(langs ...string) *Stream {
	first := m.Audio()
	if first == nil || first.Language == "" || first.Language == "und" {
		return first
	}
	for _, l := range langs {
		if lang.Same(l, first.Language) {
			return first
		}
	}
	for _, l := range langs {
		for i, st := range m.Streams {
			if st.Type == 2 && lang.Same(l, st.Language) && !extraTrack.MatchString(st.Title) {
				return &m.Streams[i]
			}
		}
	}
	return first
}

func (m *MediaInfo) first(t int) *Stream {
	for i := range m.Streams {
		if m.Streams[i].Type == t {
			return &m.Streams[i]
		}
	}
	return nil
}

// Probe runs ffprobe and maps its output to what PMS reports.
func Probe(ctx context.Context, file string) (*MediaInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_format", "-show_streams", "-show_chapters", "-of", "json", file).Output()
	if err != nil {
		return nil, err
	}
	var p struct {
		Format struct {
			FormatName string `json:"format_name"`
			Duration   string `json:"duration"`
			Size       string `json:"size"`
			BitRate    string `json:"bit_rate"`
		} `json:"format"`
		Streams []struct {
			Index        int               `json:"index"`
			CodecType    string            `json:"codec_type"`
			CodecName    string            `json:"codec_name"`
			Profile      string            `json:"profile"`
			Width        int               `json:"width"`
			Height       int               `json:"height"`
			AvgFrameRate string            `json:"avg_frame_rate"`
			Level        int               `json:"level"`
			PixFmt       string            `json:"pix_fmt"`
			ColorTrc     string            `json:"color_transfer"`
			Channels     int               `json:"channels"`
			SampleRate   string            `json:"sample_rate"`
			Tags         map[string]string `json:"tags"`
			Disposition  map[string]int    `json:"disposition"`
		} `json:"streams"`
		Chapters []struct {
			StartTime string            `json:"start_time"`
			EndTime   string            `json:"end_time"`
			Tags      map[string]string `json:"tags"`
		} `json:"chapters"`
	}
	if err := json.Unmarshal(out, &p); err != nil {
		return nil, err
	}
	dur, _ := strconv.ParseFloat(p.Format.Duration, 64)
	size, _ := strconv.ParseInt(p.Format.Size, 10, 64)
	br, _ := strconv.Atoi(p.Format.BitRate)
	info := &MediaInfo{
		Container:  containerName(p.Format.FormatName, file),
		DurationMs: int64(dur * 1000),
		Size:       size,
		BitrateK:   br / 1000,
	}
	for _, s := range p.Streams {
		st := Stream{Index: s.Index, Codec: s.CodecName, Profile: strings.ToLower(s.Profile),
			Language: s.Tags["language"], Title: s.Tags["title"], Default: s.Disposition["default"] == 1}
		switch s.CodecType {
		case "video":
			if s.Disposition["attached_pic"] == 1 {
				continue
			}
			st.Type = 1
			st.Width, st.Height, st.Level = s.Width, s.Height, s.Level
			st.FrameRate = parseRate(s.AvgFrameRate)
			st.ColorTrc = s.ColorTrc
			st.BitDepth = 8
			switch { // yuv420p10le, p010le, yuv420p12le
			case strings.Contains(s.PixFmt, "p10"), strings.HasPrefix(s.PixFmt, "p010"):
				st.BitDepth = 10
			case strings.Contains(s.PixFmt, "p12"), strings.HasPrefix(s.PixFmt, "p012"):
				st.BitDepth = 12
			}
		case "audio":
			st.Type = 2
			st.Channels = s.Channels
			st.SampleRate, _ = strconv.Atoi(s.SampleRate)
		case "subtitle":
			st.Type = 3
		default:
			continue
		}
		info.Streams = append(info.Streams, st)
	}
	for _, ch := range p.Chapters {
		start, _ := strconv.ParseFloat(ch.StartTime, 64)
		end, _ := strconv.ParseFloat(ch.EndTime, 64)
		info.Chapters = append(info.Chapters, Chapter{Title: ch.Tags["title"], StartMs: int64(start * 1000), EndMs: int64(end * 1000)})
	}
	return info, nil
}

func containerName(formatName, file string) string {
	switch {
	case strings.Contains(formatName, "matroska"):
		return "mkv"
	case strings.Contains(formatName, "mp4"):
		return "mp4"
	}
	return strings.TrimPrefix(filepath.Ext(file), ".")
}

func parseRate(r string) float64 {
	num, den, ok := strings.Cut(r, "/")
	if !ok {
		f, _ := strconv.ParseFloat(r, 64)
		return f
	}
	n, _ := strconv.ParseFloat(num, 64)
	d, _ := strconv.ParseFloat(den, 64)
	if d == 0 {
		return 0
	}
	return n / d
}
