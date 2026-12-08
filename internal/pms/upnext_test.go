package pms

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

func TestNextEpisodeIsGotReadyNearTheEnd(t *testing.T) {
	sh := &catalog.Show{ID: catalog.ShowKey(1396), TMDBID: 1396, Title: "Breaking Bad"}
	for n := 1; n <= 2; n++ {
		sh.Seasons = append(sh.Seasons, &catalog.Season{Show: sh, Number: n, Episodes: 2})
	}
	minute := int64(60_000)
	for _, tc := range []struct {
		what      string
		episode   int
		state     string
		pos, dur  int64 // minutes
		wantTitle string
	}{
		{"early", 1, "playing", 20, 47, ""},
		{"near the end", 1, "playing", 38, 47, "Breaking Bad S01E02"},
		{"last of the season", 2, "playing", 40, 47, "Breaking Bad S02E01"},
		{"paused near the end", 1, "paused", 38, 47, ""},
		{"start of a short one", 1, "playing", 2, 11, ""},
		{"second half of a short one", 1, "playing", 6, 11, "Breaking Bad S01E02"},
		{"unknown length", 1, "playing", 0, 0, ""},
	} {
		t.Run(tc.what, func(t *testing.T) {
			s := testServer()
			s.TV = fakeTV{sh}
			got := make(chan string, 10)
			s.Resolve = func(ctx context.Context, m *catalog.Movie) error {
				if ctx.Err() != nil {
					t.Error("ended with the report that started it")
				}
				got <- m.DisplayTitle()
				return nil
			}
			for range 3 { // a client reports every ten seconds
				ctx, cancel := context.WithCancel(context.Background())
				req := httptest.NewRequestWithContext(ctx, "GET", "/x", nil)
				m := &catalog.Movie{ID: catalog.EpisodeKey(1396, 1, tc.episode), Show: sh, Season: 1, Number: tc.episode}
				s.prepareNext(req, m, tc.state, tc.pos*minute, tc.dur*minute)
				cancel()
			}
			title := ""
			wait := 100 * time.Millisecond
			if tc.wantTitle != "" {
				wait = 5 * time.Second
			}
			select {
			case title = <-got:
			case <-time.After(wait):
			}
			if title != tc.wantTitle {
				t.Errorf("got %q ready, want %q", title, tc.wantTitle)
			}
			select {
			case again := <-got:
				t.Errorf("%s was picked a second time", again)
			case <-time.After(50 * time.Millisecond):
			}
		})
	}
}

// Films have no next one.
func TestNothingIsGotReadyAfterAFilm(t *testing.T) {
	s := testServer()
	s.Resolve = func(context.Context, *catalog.Movie) error { t.Error("picked something"); return nil }
	s.prepareNext(httptest.NewRequest("GET", "/x", nil), &catalog.Movie{ID: 1, Title: "Film"}, "playing", 99*60_000, 100*60_000)
	time.Sleep(30 * time.Millisecond)
}

// A client that goes on to the next episode by itself only asks for a
// decision: subtitles are fetched then, and once per start.
func TestDecisionStartsSubtitlesOnce(t *testing.T) {
	s := testServer()
	starts := 0
	s.PlayStarting = func(context.Context, *catalog.Movie) { starts++ }
	ask := func(method, path string) {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatal(fmt.Sprint(path, rec.Code, rec.Body))
		}
	}
	decision := "/video/:/transcode/universal/decision?directPlay=1&path=%2Flibrary%2Fmetadata%2F1"
	ask("GET", decision)
	ask("GET", decision)
	if starts != 1 {
		t.Errorf("%d starts after two decisions, want 1", starts)
	}
	ask("POST", "/playQueues?uri=x%2Flibrary%2Fmetadata%2F1")
	ask("GET", decision)
	if starts != 2 {
		t.Errorf("%d starts after Play was pressed, want 2", starts)
	}
}
