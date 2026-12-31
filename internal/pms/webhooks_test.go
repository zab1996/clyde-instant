package pms

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/markers"
	"github.com/zab1996/clyde-instant/internal/watch"
)

type hook struct {
	Event   string `json:"event"`
	User    bool   `json:"user"`
	Owner   bool   `json:"owner"`
	Account struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	} `json:"Account"`
	Player struct {
		Local bool   `json:"local"`
		UUID  string `json:"uuid"`
	} `json:"Player"`
	Metadata map[string]any `json:"Metadata"`
}

// hooked is a server whose owner has one webhook, and what arrives there.
func hooked(t *testing.T) (*Server, func(path string), chan hook) {
	t.Helper()
	got := make(chan hook, 50)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var h hook
		if err := json.Unmarshal([]byte(r.FormValue("payload")), &h); err != nil {
			t.Errorf("payload: %v", err)
		}
		got <- h
	}))
	t.Cleanup(listener.Close)

	sh := &catalog.Show{ID: catalog.ShowKey(1396), TMDBID: 1396, Title: "Breaking Bad", AddedAt: 1}
	sh.Seasons = []*catalog.Season{{ID: catalog.SeasonKey(1396, 1), Show: sh, Number: 1, Episodes: 2}}
	s := statusServer()
	s.TV = fakeTV{sh}
	w, err := watch.Open(t.TempDir()+"/watch.json", 1)
	if err != nil {
		t.Fatal(err)
	}
	s.Watch = w
	s.Webhooks = func(context.Context, bool) ([]string, error) { return []string{listener.URL + "?api_key=k"}, nil }
	h := s.Handler()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.SendWebhooks(ctx)
	get := func(path string) {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		token := "owner"
		if strings.Contains(path, "friend=1") {
			token = "friend"
		}
		req.Header.Set("X-Plex-Token", token)
		req.Header.Set("X-Plex-Client-Identifier", "tv-"+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
	return s, get, got
}

func events(t *testing.T, got chan hook, n int) (names []string, all []hook) {
	t.Helper()
	for range n {
		select {
		case h := <-got:
			names, all = append(names, h.Event), append(all, h)
		case <-time.After(5 * time.Second):
			t.Fatalf("only %v arrived, want %d", names, n)
		}
	}
	select {
	case h := <-got:
		t.Fatalf("one too many: %s after %v", h.Event, names)
	case <-time.After(100 * time.Millisecond):
	}
	return names, all
}

func at(key int, state string, ms int) string {
	return fmt.Sprintf("/:/timeline?ratingKey=%d&state=%s&time=%d&duration=1000000", key, state, ms)
}

func TestPlaySendsWebhooks(t *testing.T) {
	s, get, got := hooked(t)
	get(at(1, "buffering", 0))
	for _, x := range []struct {
		state string
		ms    int
	}{{"playing", 0}, {"playing", 300000}, {"paused", 310000}, {"paused", 310000}, {"playing", 310000}, {"buffering", 320000},
		{"playing", 330000}, {"playing", 910000}, {"playing", 950000}, {"stopped", 990000}, {"stopped", 990000}} {
		get(at(1, x.state, x.ms))
	}
	names, all := events(t, got, 5)
	if want := []string{"media.play", "media.pause", "media.resume", "media.scrobble", "media.stop"}; !slices.Equal(names, want) {
		t.Fatalf("events %v, want %v", names, want)
	}
	h := all[3]
	if !h.Owner || !h.User || h.Account.Title != "ryan" || h.Account.ID != 1 || h.Player.UUID != "tv-owner" {
		t.Errorf("who and where: %+v", h)
	}
	if h.Metadata["type"] != "movie" || h.Metadata["librarySectionType"] != "movie" || h.Metadata["viewOffset"] != 910000.0 ||
		h.Metadata["duration"] != 1000000.0 || h.Metadata["Media"] != nil {
		t.Errorf("metadata: %v", h.Metadata)
	}
	if p := s.Plays(); len(p) != 1 || !p[0].Watched || p[0].PositionMs != 990000 {
		t.Errorf("plays: %+v", p)
	}
}

// Stopped in the credits with no report past 90 % before: watched, then
// stopped. A friend's play names the friend.
func TestStopNearTheEndIsWatched(t *testing.T) {
	_, get, got := hooked(t)
	ep := catalog.EpisodeKey(1396, 1, 2)
	get(at(ep, "playing", 880000) + "&friend=1")
	get(at(ep, "stopped", 930000) + "&friend=1")
	names, all := events(t, got, 3)
	if want := []string{"media.play", "media.scrobble", "media.stop"}; !slices.Equal(names, want) {
		t.Fatalf("events %v, want %v", names, want)
	}
	h := all[1]
	if h.User || !h.Owner || h.Account.Title != "kact" || h.Account.ID != 2 {
		t.Errorf("who: %+v", h)
	}
	m := h.Metadata
	if m["type"] != "episode" || m["parentIndex"] != 1.0 || m["index"] != 2.0 || m["grandparentTitle"] != "Breaking Bad" ||
		m["grandparentGuid"] != "tmdb://1396" || m["guid"] != "tmdb://62002" || m["librarySectionType"] != "show" {
		t.Errorf("episode: %v", m)
	}
	if g := fmt.Sprint(m["Guid"]); !strings.Contains(g, "tmdb://62002") || strings.Contains(g, "1396") {
		t.Errorf("Guid %s: want the episode's id, never the show's", g)
	}
}

// Browsing is not playing: neither details, nor a play that never started,
// nor marking a title watched from its page.
func TestBrowsingIsNoPlay(t *testing.T) {
	s, get, got := hooked(t)
	get("/library/metadata/1")
	get(at(1, "buffering", 0))
	get(at(1, "stopped", 0))
	get("/:/scrobble?key=1&identifier=com.plexapp.plugins.library")
	events(t, got, 0)
	if p := s.Plays(); len(p) != 0 {
		t.Errorf("plays: %+v", p)
	}
}

// An app that says "watched" itself while it plays counts, once.
func TestScrobbleWhilePlaying(t *testing.T) {
	_, get, got := hooked(t)
	get(at(1, "playing", 850000))
	get("/:/scrobble?key=1&identifier=com.plexapp.plugins.library")
	get(at(1, "playing", 880000))
	get(at(1, "playing", 920000))
	if names, _ := events(t, got, 2); !slices.Equal(names, []string{"media.play", "media.scrobble"}) {
		t.Fatalf("events %v", names)
	}
}

// Another quality starts a new session; it stays one play in the list.
func TestQualityChangeIsOnePlay(t *testing.T) {
	s, get, _ := hooked(t)
	get(at(1, "playing", 100000))
	get(at(1, "stopped", 110000))
	get(at(1, "playing", 110000))
	if p := s.Plays(); len(p) != 1 || p[0].State != "playing" {
		t.Errorf("plays: %+v", p)
	}
}

// stopStream is the app stopping its stream (transcode/stop), bound to key.
func stopStream(s *Server, id string) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Plex-Client-Identifier", "tv-owner")
	s.sessions.bindTranscode(req, id, nil)
	s.sessions.stopTranscode(id)
}

// Another quality or track stops the stream and starts one, and the stop may
// come late: the play goes on.
func TestStreamStopIsNotTheEnd(t *testing.T) {
	s, get, got := hooked(t)
	get(at(1, "playing", 300000))
	stopStream(s, "a")
	get(at(1, "playing", 310000))
	get(at(1, "paused", 320000))
	stopStream(s, "b")
	get(at(1, "paused", 320000))
	s.endPlays("", 0, 0)
	get(at(1, "playing", 320000))
	names, _ := events(t, got, 3)
	if want := []string{"media.play", "media.pause", "media.resume"}; !slices.Equal(names, want) {
		t.Fatalf("events %v, want %v", names, want)
	}
	if p := s.Plays(); len(p) != 1 {
		t.Errorf("plays: %+v", p)
	}
}

// At the end the stream stops first, then the player reports: watched and
// stopped, once.
func TestStreamStopThenPlayerStop(t *testing.T) {
	s, get, got := hooked(t)
	get(at(1, "playing", 890000))
	stopStream(s, "a")
	get(at(1, "stopped", 930000))
	names, all := events(t, got, 3)
	if want := []string{"media.play", "media.scrobble", "media.stop"}; !slices.Equal(names, want) {
		t.Fatalf("events %v, want %v", names, want)
	}
	if all[2].Metadata["viewOffset"] != 930000.0 {
		t.Errorf("stopped at %v", all[2].Metadata["viewOffset"])
	}
}

// A player that says nothing more is stopped after the grace, or as soon as
// it plays something else.
func TestStreamStopEndsLater(t *testing.T) {
	s, get, got := hooked(t)
	get(at(1, "playing", 300000))
	stopStream(s, "a")
	s.endPlays("", 0, 0)
	events(t, got, 1)
	s.plays.mu.Lock()
	s.plays.list[0].cut = time.Now().Add(-cutGrace)
	s.plays.mu.Unlock()
	s.endPlays("", 0, 0)
	if names, _ := events(t, got, 1); names[0] != "media.stop" {
		t.Fatalf("events %v", names)
	}

	get(at(1, "playing", 300000))
	stopStream(s, "b")
	get(at(catalog.EpisodeKey(1396, 1, 1), "playing", 0))
	if names, _ := events(t, got, 3); !slices.Equal(names, []string{"media.play", "media.stop", "media.play"}) {
		t.Fatalf("events %v", names)
	}
}

// A viewer plex.tv cannot name is not sent without a name: listeners would
// count the play as the owner's.
func TestUnnamedViewer(t *testing.T) {
	s, get, got := hooked(t)
	s.Account = func(context.Context, int64) Account { return Account{} }
	get(at(1, "playing", 0))
	if _, all := events(t, got, 1); all[0].Account.Title != "Unknown" || all[0].User {
		t.Errorf("who: %+v", all[0])
	}
}

// The tracker matches the Plex username, whatever name is on show.
func TestWebhookNamesTheUsername(t *testing.T) {
	s, get, got := hooked(t)
	s.Account = func(context.Context, int64) Account { return Account{Name: "Mash", Username: "mash2k3", Owner: true} }
	get(at(1, "playing", 0))
	if _, all := events(t, got, 1); all[0].Account.Title != "mash2k3" {
		t.Errorf("who: %+v", all[0])
	}
}

// Stopping in long credits is watched; opening credits do not count.
func TestCreditsCountAsWatched(t *testing.T) {
	for _, c := range []struct {
		name    string
		credits []int64
		want    []string
	}{
		{"end credits", []int64{20000, 820000}, []string{"media.play", "media.scrobble", "media.stop"}},
		{"opening credits only", []int64{20000}, []string{"media.play", "media.stop"}},
		{"after the point that counts anyway", []int64{950000}, []string{"media.play", "media.stop"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, get, got := hooked(t)
			looked := make(chan struct{}, 10)
			s.Markers = func(context.Context, *catalog.Movie) []markers.Marker {
				var out []markers.Marker
				for _, ms := range c.credits {
					out = append(out, markers.Marker{Type: "credits", StartMs: ms, EndMs: ms + 30000})
				}
				looked <- struct{}{}
				return out
			}
			m := s.item(context.Background(), 1)
			info := *m.Info()
			info.DurationMs = 1000000
			m.SetStream("", &info)
			get(at(1, "playing", 810000))
			<-looked
			time.Sleep(50 * time.Millisecond) // the answer being kept
			get(at(1, "playing", 815000))
			get(at(1, "stopped", 830000))
			if names, _ := events(t, got, len(c.want)); !slices.Equal(names, c.want) {
				t.Fatalf("events %v, want %v", names, c.want)
			}
			if n := len(looked); n != 0 {
				t.Errorf("credits looked up %d more times", n)
			}
		})
	}
}
