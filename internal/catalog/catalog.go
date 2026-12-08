// Package catalog holds the titles Clyde Instant shows to Plex clients.
//
// For the protocol spike it is a JSON file of local files; resolve-on-play
// from usenet/debrid replaces the File field in a later phase.
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Movie struct {
	ID            int      `json:"id"`
	TMDBID        int      `json:"tmdb_id"`
	Title         string   `json:"title"`
	Year          int      `json:"year"`
	Summary       string   `json:"summary"`
	Tagline       string   `json:"tagline"`
	ContentRating string   `json:"content_rating"`
	Studio        string   `json:"studio"`
	Released      string   `json:"released"` // YYYY-MM-DD
	Genres        []string `json:"genres"`
	Poster        string   `json:"poster"` // local path
	Art           string   `json:"art"`    // local path
	File          string   `json:"file"`
	AddedAt       int64    `json:"added_at"`

	// Remote movies (no File) are filled from TMDB and resolved on demand.
	IMDbID           string `json:"imdb_id"`
	Runtime          int    `json:"runtime"`
	OriginalLanguage string `json:"original_language"`
	AvailableFrom    string `json:"-"` // YYYY-MM-DD: first digital/physical/TV release
	PosterPath       string `json:"-"` // TMDB image paths
	ArtPath          string `json:"-"`

	Media *MediaInfo `json:"-"`

	// Episodes: the show and position. IMDbID is the show's (what
	// Torrentio and indexers search by); Title is the episode's.
	Show           *Show `json:"-"`
	Season, Number int   `json:"-"`

	mu                sync.RWMutex
	streamURL         string
	release, provider string
	sidecars          []Sidecar
	pickedFor         string // the client class the release was picked for ("" any app)
}

// SetPickedFor records which kind of client the current release was chosen
// for ("browser" when narrowed to what a browser plays).
func (m *Movie) SetPickedFor(class string) {
	m.mu.Lock()
	m.pickedFor = class
	m.mu.Unlock()
}

// PickedFor is the kind of client the current release was chosen for.
func (m *Movie) PickedFor() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.pickedFor
}

// Sidecar is an external subtitle file offered beside the media.
type Sidecar struct {
	Language string // ISO 639-1
	Code2    string // ISO 639-2/B, Plex's languageCode
	Name     string // "English"
	Provider string
	Release  string
	HI       bool
	Path     string
	Selected bool // turned on when playback starts
}

// SetSidecars replaces the external subtitles offered for the title.
func (m *Movie) SetSidecars(s []Sidecar) {
	m.mu.Lock()
	m.sidecars = append([]Sidecar(nil), s...)
	m.mu.Unlock()
}

// Sidecars are the external subtitles offered for the title.
func (m *Movie) Sidecars() []Sidecar {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]Sidecar(nil), m.sidecars...)
}

// IsEpisode reports whether this is a TV episode.
func (m *Movie) IsEpisode() bool { return m.Show != nil }

// Remote reports whether the movie is resolved on demand rather than a file.
func (m *Movie) Remote() bool { return m.File == "" }

// Info returns the current media info (a placeholder until resolved).
func (m *Movie) Info() *MediaInfo {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.Media
}

// StreamURL is where the movie's bytes come from once resolved: the debrid
// link for remote movies.
func (m *Movie) StreamURL() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.streamURL
}

// SetStream records a resolution: the URL and the media info probed from it.
func (m *Movie) SetStream(url string, info *MediaInfo) {
	m.mu.Lock()
	m.streamURL, m.Media = url, info
	m.mu.Unlock()
}

// SetOrigin records which release and debrid account the stream came from.
func (m *Movie) SetOrigin(release, provider string) {
	m.mu.Lock()
	m.release, m.provider = release, provider
	m.mu.Unlock()
}

// Origin is the release and account set by SetOrigin; empty for local files.
func (m *Movie) Origin() (release, provider string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.release, m.provider
}

// Source is what ffmpeg/ffprobe should read: the local file or the stream URL.
func (m *Movie) Source() string {
	if !m.Remote() {
		return m.File
	}
	return m.StreamURL()
}

// Placeholder is the media info shown for a remote movie before it is
// resolved: a typical 1080p H.264/AAC MKV of the movie's runtime.
func Placeholder(runtimeMinutes int) *MediaInfo {
	if runtimeMinutes <= 0 {
		runtimeMinutes = 100
	}
	return &MediaInfo{Container: "mkv", DurationMs: int64(runtimeMinutes) * 60000, Placeholder: true,
		Streams: []Stream{
			{Index: 0, Type: 1, Codec: "h264", Profile: "high", Width: 1920, Height: 1080, FrameRate: 23.976, BitDepth: 8, Level: 41},
			{Index: 1, Type: 2, Codec: "aac", Language: "eng", Channels: 2, SampleRate: 48000, Default: true},
		}}
}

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
	Level      int
	Channels   int
	SampleRate int
	Default    bool
}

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

func (m *MediaInfo) first(t int) *Stream {
	for i := range m.Streams {
		if m.Streams[i].Type == t {
			return &m.Streams[i]
		}
	}
	return nil
}

type Catalog struct {
	Movies []*Movie
	byID   map[int]*Movie
}

// Load reads the catalogue file and probes every file with ffprobe. Relative
// paths are resolved against the catalogue file's directory.
func Load(ctx context.Context, path string) (*Catalog, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		// No local files: the whole catalogue comes from TMDB.
		raw = []byte(`{"movies":[]}`)
	} else if err != nil {
		return nil, err
	}
	var doc struct {
		Movies []*Movie `json:"movies"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	base := filepath.Dir(path)
	c := &Catalog{byID: map[int]*Movie{}}
	for _, m := range doc.Movies {
		if m.Remote() {
			if m.AddedAt == 0 {
				m.AddedAt = time.Now().Unix()
			}
			m.Media = Placeholder(m.Runtime)
			c.Movies = append(c.Movies, m)
			c.byID[m.ID] = m
			continue
		}
		for _, p := range []*string{&m.File, &m.Poster, &m.Art} {
			if *p != "" && !filepath.IsAbs(*p) {
				*p = filepath.Join(base, *p)
			}
		}
		if m.AddedAt == 0 {
			if st, err := os.Stat(m.File); err == nil {
				m.AddedAt = st.ModTime().Unix()
			}
		}
		info, err := Probe(ctx, m.File)
		if err != nil {
			return nil, fmt.Errorf("probe %s: %w", m.File, err)
		}
		m.Media = info
		c.Movies = append(c.Movies, m)
		c.byID[m.ID] = m
	}
	return c, nil
}

// New builds a catalogue from already-probed movies.
func New(movies ...*Movie) *Catalog {
	c := &Catalog{byID: map[int]*Movie{}}
	for _, m := range movies {
		c.Movies = append(c.Movies, m)
		c.byID[m.ID] = m
	}
	return c
}

func (c *Catalog) Movie(id int) *Movie { return c.byID[id] }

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
			st.BitDepth = 8
			if strings.Contains(s.PixFmt, "10") {
				st.BitDepth = 10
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

// The methods below let a fixed catalogue act as a pms.Library.

func (c *Catalog) Get(_ context.Context, id int) *Movie { return c.Movie(id) }

func (c *Catalog) All(context.Context) []*Movie { return c.Movies }

// Row returns the named home row; a fixed catalogue only has "recent".
func (c *Catalog) Row(_ context.Context, name string) []*Movie {
	if name == "recent" {
		return c.Movies
	}
	return nil
}

func (c *Catalog) Search(_ context.Context, q string) []*Movie {
	q = strings.ToLower(strings.TrimSpace(q))
	var out []*Movie
	for _, m := range c.Movies {
		if q != "" && strings.Contains(strings.ToLower(m.Title), q) {
			out = append(out, m)
		}
	}
	return out
}
