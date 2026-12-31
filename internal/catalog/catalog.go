// Package catalog holds the titles Clyde Instant shows to Plex clients:
// movies, shows and episodes, and the release each one plays. Titles come from
// TMDB and are resolved when opened; catalog.json can add local files.
package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Movie is a playable item: a film or, when Show is set, an episode.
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
	// Credits shown on the details page.
	Cast      []Person `json:"-"`
	Directors []string `json:"-"`
	Writers   []string `json:"-"`

	Media *MediaInfo `json:"-"`

	// Episodes: the show and position. IMDbID is the show's (what
	// Torrentio and indexers search by); Title is the episode's.
	Show           *Show `json:"-"`
	Season, Number int   `json:"-"`
	EpisodeTMDBID  int   `json:"-"` // TMDB's id of the episode itself, 0 unknown

	mu                sync.RWMutex
	streamURL         string
	release, provider string
	sidecars          []Sidecar
	pick              Pick
}

// Person is one cast member: the actor, the character, the TMDB photo path.
type Person struct {
	Name, Role, Photo string
}

// Pick says what the current release was chosen with.
type Pick struct {
	Client   string // "browser" when narrowed to what a browser plays, "" any app
	Asked    string // the Version the viewer has
	Version  string // the Version it passed (a fallback when that one had nothing)
	Revision int    // of the owner's Versions at that time
	OptsKey  string // the resolver key it was narrowed with ("" none)
}

// SetPick records what the current release was chosen with.
func (m *Movie) SetPick(p Pick) {
	m.mu.Lock()
	m.pick = p
	m.mu.Unlock()
}

// Pick is what the current release was chosen with.
func (m *Movie) Pick() Pick {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.pick
}

// StableAdded is a fixed "added" time for a title from TMDB: noon UTC on the
// day it came out, else a fixed day. Plex apps keep pictures by an address
// holding it, so it must not change when the server restarts.
func StableAdded(released string) int64 {
	if t, err := time.Parse("2006-01-02", released); err == nil {
		return t.Add(12 * time.Hour).Unix()
	}
	return time.Date(2000, 1, 1, 12, 0, 0, 0, time.UTC).Unix()
}

// View is a copy of the title's details without a release: what one kind of
// viewer plays is kept apart from the others'.
func (m *Movie) View() *Movie {
	v := &Movie{ID: m.ID, TMDBID: m.TMDBID, Title: m.Title, Year: m.Year, Summary: m.Summary, Tagline: m.Tagline,
		ContentRating: m.ContentRating, Studio: m.Studio, Released: m.Released, Genres: m.Genres, Poster: m.Poster, Art: m.Art,
		File: m.File, AddedAt: m.AddedAt, IMDbID: m.IMDbID, Runtime: m.Runtime, OriginalLanguage: m.OriginalLanguage,
		AvailableFrom: m.AvailableFrom, PosterPath: m.PosterPath, ArtPath: m.ArtPath, Cast: m.Cast, Directors: m.Directors,
		Writers: m.Writers, Show: m.Show, Season: m.Season, Number: m.Number, EpisodeTMDBID: m.EpisodeTMDBID}
	v.Media = Placeholder(m.Runtime)
	return v
}

// TakeStream takes over from's release, media info and subtitles.
func (m *Movie) TakeStream(from *Movie) {
	from.mu.RLock()
	media, url, release, provider, sidecars, pick := from.Media, from.streamURL, from.release, from.provider, from.sidecars, from.pick
	from.mu.RUnlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Media, m.streamURL, m.release, m.provider, m.sidecars, m.pick = media, url, release, provider, sidecars, pick
}

// DisplayTitle names the item on its own: an episode with its show and
// number ("Severance S02E03").
func (m *Movie) DisplayTitle() string {
	if m.IsEpisode() {
		return fmt.Sprintf("%s S%02dE%02d", m.Show.Title, m.Season, m.Number)
	}
	return m.Title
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
	// Pending: found but not downloaded yet (no Path). It downloads when a
	// player asks for the file, which is Play: apps that load every listed
	// subtitle as playback starts (Plezy) never ask again for the list.
	Pending bool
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

// Catalog is a fixed set of movies (catalog.json).
type Catalog struct {
	Movies []*Movie
	byID   map[int]*Movie
}

// Load reads the catalogue file and probes every file with ffprobe. Relative
// paths are resolved against the catalogue file's directory. A file that is
// missing or unreadable is left out: one bad entry must not stop the server.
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
	var movies []*Movie
	for _, m := range doc.Movies {
		if m.Remote() {
			if m.AddedAt == 0 {
				m.AddedAt = time.Now().Unix()
			}
			m.Media = Placeholder(m.Runtime)
			movies = append(movies, m)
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
			slog.Warn("local file left out: it cannot be read", "title", m.Title, "file", m.File, "err", err)
			continue
		}
		m.Media = info
		movies = append(movies, m)
	}
	return New(movies...), nil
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
