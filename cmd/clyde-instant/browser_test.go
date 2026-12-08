package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/pms"
	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/resolve"
	"github.com/zab1996/clyde-instant/internal/scrape"
)

// clips is Usenet with small real files; opened lists what was tried.
type clips struct {
	files  map[string]string // release -> file
	order  []string
	opened []string

	searches int
}

func (*clips) Ready() bool { return true }
func (c *clips) Search(_ context.Context, _ resolve.Movie, found func([]scrape.Result)) error {
	c.searches++
	var out []scrape.Result
	for _, title := range c.order {
		out = append(out, scrape.Result{Title: title, SizeGB: 4, Source: "Geek", NZBURL: title})
	}
	found(out)
	return nil
}
func (c *clips) Open(_ context.Context, r scrape.Result) (*resolve.Resolution, error) {
	c.opened = append(c.opened, r.Title)
	return &resolve.Resolution{URL: c.files[r.Title], Provider: "usenet"}, nil
}

func clip(t *testing.T, audio string) string {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	path := filepath.Join(t.TempDir(), audio+".mkv")
	out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x240:rate=10", "-f", "lavfi", "-i", "sine",
		"-t", "1", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", audio, path).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, out)
	}
	return path
}

// openInBrowser opens the film's page in Plex Web and returns its release.
func openInBrowser(t *testing.T, od *onDemand) string {
	t.Helper()
	m := &catalog.Movie{ID: 1, TMDBID: 1, IMDbID: "tt1", Title: "Whalefall", Year: 2026, Runtime: 100}
	m.SetStream("", catalog.Placeholder(100))
	release := ""
	resolve := func(ctx context.Context, v *catalog.Movie) error {
		err := od.resolve(ctx, v)
		release, _ = v.Origin()
		return err
	}
	s := &pms.Server{Catalog: catalog.New(m), Resolve: resolve, DirectPlayOnly: func() bool { return true },
		Authorize: func(context.Context, string) (bool, error) { return true, nil }}
	req := httptest.NewRequest("GET", "/library/metadata/1?X-Plex-Token=t&X-Plex-Product=Plex+Web&X-Plex-Platform=Firefox", nil)
	s.Handler().ServeHTTP(httptest.NewRecorder(), req)
	s.WaitPrepared() // the details answer; the release is got ready meanwhile
	return release
}

func TestBrowserStopsTryingReleasesOfUnknownAudio(t *testing.T) {
	dolby, aac := clip(t, "eac3"), clip(t, "aac")
	silent := []string{"Whalefall.2026.1080p.WEB.H.264-AAA", "Whalefall.2026.1080p.WEB.H264-BBB", "Whalefall.2026.1080p.WEB.H264-CCC", "Whalefall.2026.1080p.WEB.H264-DDD"}
	small := "Whalefall.2026.720p.WEBRip.x264.AAC-YTS"
	setup := func(c *clips) *onDemand {
		od := testApp(t)
		must(t, od.cfg.Update(func(c *config.Config) error { c.Playback.DirectPlayOnly = true; return nil }))
		must(t, od.SaveVersion("1080p", rank.Version{"max_resolution": "1080p", "resolution_wanted": "==", "fallback_version": "720p"}))
		must(t, od.SaveVersion("720p", rank.Version{"max_resolution": "720p", "resolution_wanted": "<="}))
		must(t, od.SetActiveVersion("1080p"))
		od.resolver.Usenet = c
		return od
	}

	t.Run("goes on to one that says AAC", func(t *testing.T) {
		c := &clips{files: map[string]string{small: aac}, order: append(slices.Clone(silent), small)}
		for _, s := range silent {
			c.files[s] = dolby
		}
		od := setup(c)
		if got := openInBrowser(t, od); got != small {
			t.Fatalf("plays %q, want %q", got, small)
		}
		if len(c.opened) != silentTries+1 {
			t.Errorf("tried %v", c.opened)
		}
		// Later, what was found out still counts.
		c.opened = nil
		od.resolver.ForgetPicks()
		openInBrowser(t, od)
		for _, o := range c.opened {
			if slices.Contains(silent[:silentTries], o) {
				t.Errorf("%s was tested again", o)
			}
		}
	})
	t.Run("finds a 1080p one far down the list", func(t *testing.T) {
		low := "Whalefall.2026.1080p.WEB.AAC2.0.H264-LOW"
		c := &clips{files: map[string]string{small: aac, low: aac}}
		for i := range 12 {
			title := fmt.Sprintf("Whalefall.2026.1080p.WEB.H264-G%02d", i)
			c.files[title] = dolby
			c.order = append(c.order, title)
		}
		c.order = append(c.order, small, low)
		od := setup(c)
		v := rank.Version{"max_resolution": "1080p", "resolution_wanted": "==", "fallback_version": "720p",
			"preferred_filter_out": []any{[]any{"LOW", 5000.0}}} // ranked last
		must(t, od.SaveVersion("1080p", v))
		if got := openInBrowser(t, od); got != low || len(c.opened) != silentTries+1 {
			t.Errorf("plays %q after trying %s, want %q", got, strings.Join(c.opened, ", "), low)
		}
	})
	t.Run("takes the Version's pick when sound may be converted", func(t *testing.T) {
		c := &clips{files: map[string]string{small: aac}, order: append(slices.Clone(silent), small)}
		for _, s := range silent {
			c.files[s] = dolby
		}
		od := setup(c)
		openInBrowser(t, od) // finds out that they are Dolby
		c.opened = nil
		must(t, od.cfg.Update(func(c *config.Config) error { c.Playback.ConvertBrowserAudio = true; return nil }))
		od.browserRulesChanged()
		if got := openInBrowser(t, od); got != silent[0] || len(c.opened) != 1 {
			t.Errorf("plays %q after trying %v, want %q at once", got, c.opened, silent[0])
		}
	})
	t.Run("tries the others when nothing else plays", func(t *testing.T) {
		c := &clips{files: map[string]string{}, order: silent}
		for _, s := range silent {
			c.files[s] = dolby
		}
		c.files[silent[3]] = aac
		if got := openInBrowser(t, setup(c)); got != silent[3] {
			t.Errorf("plays %q after trying %s", got, strings.Join(c.opened, ", "))
		}
	})
}

// Two people with different Versions: one search, two picks, each their own.
func TestViewersShareTheSearchNotThePick(t *testing.T) {
	file := clip(t, "aac")
	c := &clips{files: map[string]string{}, order: []string{"Whalefall.2026.1080p.BluRay.x264-AAA", "Whalefall.2026.2160p.WEB-DL.x264-BBB"}}
	for _, o := range c.order {
		c.files[o] = file
	}
	od := testApp(t)
	od.resolver.Usenet = c
	must(t, od.SaveVersion("HD", rank.Version{"max_resolution": "1080p", "resolution_wanted": "=="}))
	must(t, od.SaveVersion("UHD", rank.Version{"max_resolution": "2160p", "resolution_wanted": "=="}))
	must(t, od.SetActiveVersion("HD"))
	must(t, od.cfg.Update(func(c *config.Config) error { c.UserVersions = map[string]string{"2": "UHD"}; return nil }))

	m := &catalog.Movie{ID: 1, TMDBID: 1, IMDbID: "tt1", Title: "Whalefall", Year: 2026, Runtime: 100}
	m.SetStream("", catalog.Placeholder(100))
	got := map[int64]string{}
	s := &pms.Server{Catalog: catalog.New(m), VersionFor: od.versionName,
		Resolve: func(ctx context.Context, v *catalog.Movie) error {
			err := od.resolve(ctx, v)
			got[pms.ViewerID(ctx)], _ = v.Origin()
			return err
		},
		Viewer:    func(_ context.Context, token string) int64 { return map[string]int64{"a": 1, "b": 2, "c": 3}[token] },
		Authorize: func(context.Context, string) (bool, error) { return true, nil }}
	for _, token := range []string{"a", "b", "c", "a", "b"} {
		s.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/library/metadata/1?X-Plex-Token="+token, nil))
		s.WaitPrepared()
	}
	if got[1] != c.order[0] || got[2] != c.order[1] {
		t.Errorf("picks: %v", got)
	}
	if _, asked := got[3]; asked {
		t.Error("someone with the same Version should get the pick that is there")
	}
	if c.searches != 1 || len(c.opened) != 2 {
		t.Errorf("%d searches, opened %v; want one search and one file each", c.searches, c.opened)
	}
}

// Which subtitle language the settings turn on for the audio that plays.
func TestSubtitleOnFollowsTheSettings(t *testing.T) {
	od := testApp(t)
	for _, tc := range []struct {
		mode, audio, want string
	}{
		{"always", "eng", "en"},
		{"never", "fre", ""},
		{"", "fre", "en"}, // default: only when the audio is in another language
		{"", "eng", ""},
		{"", "", ""}, // unknown audio: leave them off
	} {
		must(t, od.cfg.Update(func(c *config.Config) error {
			c.Subs.Languages, c.Subs.Select = []string{"en"}, tc.mode
			return nil
		}))
		if got := od.subs.subtitleOn(context.Background(), tc.audio); got != tc.want {
			t.Errorf("select %q, audio %q: %q, want %q", tc.mode, tc.audio, got, tc.want)
		}
	}
}
