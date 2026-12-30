package pms

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// statusServer is a test server with an owner (token "owner", account 1)
// and a friend (token "friend", account 2).
func statusServer() *Server {
	s := testServer()
	ids := map[string]int64{"owner": 1, "friend": 2}
	s.Viewer = func(_ context.Context, token string) int64 { return ids[token] }
	s.Account = func(_ context.Context, id int64) Account {
		switch id {
		case 1:
			return Account{Name: "ryan", Owner: true}
		case 2:
			return Account{Name: "kact", Thumb: "https://plex.tv/users/abc/avatar"}
		}
		return Account{}
	}
	return s
}

func play(t *testing.T, h http.Handler, token, client, state string) {
	t.Helper()
	req := httptest.NewRequest("GET", "/:/timeline?ratingKey=1&state="+state+"&time=60000&duration=120021", nil)
	req.Header.Set("X-Plex-Token", token)
	req.Header.Set("X-Plex-Client-Identifier", client)
	req.Header.Set("X-Plex-Product", "Plex for iOS")
	req.Header.Set("X-Plex-Device-Name", client+"'s iPhone")
	req.Header.Set("X-Plex-Platform", "iOS")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code >= 400 {
		t.Fatalf("timeline: %d %s", rec.Code, rec.Body.String())
	}
}

type sessionsAnswer struct {
	MediaContainer struct {
		Size     int `json:"size"`
		Metadata []struct {
			Title      string `json:"title"`
			SessionKey string `json:"sessionKey"`
			ViewOffset int64  `json:"viewOffset"`
			Media      []struct {
				Part []struct {
					Decision string `json:"decision"`
				} `json:"Part"`
			} `json:"Media"`
			User struct {
				ID    string `json:"id"`
				Title string `json:"title"`
				Thumb string `json:"thumb"`
			} `json:"User"`
			Player struct {
				MachineIdentifier string `json:"machineIdentifier"`
				Product           string `json:"product"`
				State             string `json:"state"`
				Title             string `json:"title"`
				UserID            int64  `json:"userID"`
			} `json:"Player"`
			Session struct {
				ID       string `json:"id"`
				Location string `json:"location"`
			} `json:"Session"`
		} `json:"Metadata"`
	} `json:"MediaContainer"`
}

func statusFor(t *testing.T, h http.Handler, token string) sessionsAnswer {
	t.Helper()
	req := httptest.NewRequest("GET", "/status/sessions", nil)
	req.Header.Set("X-Plex-Token", token)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var a sessionsAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		t.Fatalf("%v: %s", err, rec.Body.String())
	}
	return a
}

func TestStatusSessionsShowsWhoIsPlaying(t *testing.T) {
	s := statusServer()
	h := s.Handler()
	play(t, h, "owner", "c-owner", "playing")
	play(t, h, "friend", "c-friend", "paused")

	all := statusFor(t, h, "owner").MediaContainer
	if all.Size != 2 || len(all.Metadata) != 2 {
		t.Fatalf("owner sees %d sessions, want 2", all.Size)
	}
	var kact = -1
	for i, m := range all.Metadata {
		if m.User.Title == "kact" {
			kact = i
		}
	}
	if kact < 0 {
		t.Fatalf("no session for kact: %+v", all.Metadata)
	}
	m := all.Metadata[kact]
	if m.Title != "Night of the Living Dead" || m.ViewOffset != 60000 || m.SessionKey == "" {
		t.Errorf("item = %+v", m)
	}
	if m.User.ID != "2" || m.User.Thumb == "" {
		t.Errorf("user = %+v", m.User)
	}
	if m.Player.MachineIdentifier != "c-friend" || m.Player.State != "paused" || m.Player.Product != "Plex for iOS" ||
		m.Player.Title != "c-friend's iPhone" || m.Player.UserID != 2 {
		t.Errorf("player = %+v", m.Player)
	}
	if m.Session.ID != "c-friend" || m.Session.Location != "lan" {
		t.Errorf("session = %+v", m.Session)
	}
	if len(m.Media) == 0 || len(m.Media[0].Part) == 0 || m.Media[0].Part[0].Decision != "directplay" {
		t.Errorf("media = %+v", m.Media)
	}

	mine := statusFor(t, h, "friend").MediaContainer
	if mine.Size != 1 || mine.Metadata[0].User.Title != "kact" {
		t.Errorf("friend sees %+v, want only their own session", mine.Metadata)
	}

	play(t, h, "friend", "c-friend", "stopped")
	if n := statusFor(t, h, "owner").MediaContainer.Size; n != 1 {
		t.Errorf("after the friend stopped, owner sees %d sessions, want 1", n)
	}
}

// readNotice reads websocket messages until one mentions want.
func readNotice(t *testing.T, c *websocket.Conn, want string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		_, b, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %q: %v", want, err)
		}
		if strings.Contains(string(b), want) {
			return string(b)
		}
	}
}

func TestWebsocketSendsPlayingNotifications(t *testing.T) {
	s := statusServer()
	h := s.Handler()
	srv := httptest.NewServer(h)
	defer srv.Close()
	dial := func(token string) *websocket.Conn {
		ws := "ws" + strings.TrimPrefix(srv.URL, "http") + "/:/websockets/notifications?filters=playing&X-Plex-Token=" + token
		c, _, err := websocket.Dial(context.Background(), ws, nil)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	owner, friend := dial("owner"), dial("friend")
	defer owner.CloseNow()
	defer friend.CloseNow()
	waitListeners(t, s, 2)

	play(t, h, "friend", "c-friend", "playing")
	msg := readNotice(t, owner, `"state":"playing"`)
	for _, want := range []string{`"NotificationContainer"`, `"type":"playing"`, `"PlaySessionStateNotification"`,
		`"clientIdentifier":"c-friend"`, `"key":"/library/metadata/1"`, `"viewOffset":60000`} {
		if !strings.Contains(msg, want) {
			t.Errorf("notification lacks %s: %s", want, msg)
		}
	}
	readNotice(t, friend, `"clientIdentifier":"c-friend"`)

	// The owner's own play is not sent to the friend.
	play(t, h, "owner", "c-owner", "playing")
	readNotice(t, owner, `"clientIdentifier":"c-owner"`)
	play(t, h, "friend", "c-friend", "stopped")
	if got := readNotice(t, friend, `"clientIdentifier"`); !strings.Contains(got, `"c-friend"`) || !strings.Contains(got, `"state":"stopped"`) {
		t.Errorf("friend got %s, want only their own stop", got)
	}
}

func TestEventsourceSendsPlayingNotifications(t *testing.T) {
	s := statusServer()
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/:/eventsource/notifications?X-Plex-Token=owner", nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	resp, err := http.DefaultClient.Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	waitListeners(t, s, 1)
	play(t, s.Handler(), "friend", "c-friend", "playing")
	sc := bufio.NewScanner(resp.Body)
	var event string
	for sc.Scan() {
		line := sc.Text()
		if v, ok := strings.CutPrefix(line, "event: "); ok {
			event = v
		}
		if v, ok := strings.CutPrefix(line, "data: "); ok && event == "playing" {
			if !strings.HasPrefix(v, `{"PlaySessionStateNotification":{`) || !strings.Contains(v, `"c-friend"`) {
				t.Errorf("data = %s", v)
			}
			return
		}
	}
	t.Fatalf("no playing event: %v", sc.Err())
}

func waitListeners(t *testing.T, s *Server, n int) {
	t.Helper()
	for range 100 {
		s.notifier.mu.Lock()
		got := len(s.notifier.listeners)
		s.notifier.mu.Unlock()
		if got >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("listeners never reached %d", n)
}

// The Dashboard's Video, Audio and Subtitle lines come from the tracks in use;
// without them it says "None" (scumball's report).
func TestStatusSessionsListTheTracksInUse(t *testing.T) {
	s := statusServer()
	cat := remoteMKV()
	cat.Movie(1).SetStream("http://x/y", &catalog.MediaInfo{Container: "mkv", DurationMs: 120021, Streams: []catalog.Stream{
		{Index: 0, Type: 1, Codec: "hevc", Width: 3840, Height: 2160},
		{Index: 1, Type: 2, Codec: "eac3", Language: "eng", Channels: 6},
		{Index: 2, Type: 2, Codec: "aac", Language: "fra", Channels: 2},
		{Index: 3, Type: 3, Codec: "subrip", Language: "eng"}}})
	s.Catalog = cat
	h := s.Handler()
	play(t, h, "friend", "c-friend", "playing")
	get := func() string {
		req := httptest.NewRequest("GET", "/status/sessions", nil)
		req.Header.Set("X-Plex-Token", "owner")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Body.String()
	}
	mode := func(fn func(*Session)) {
		s.sessions.mu.Lock()
		defer s.sessions.mu.Unlock()
		fn(s.sessions.byClient["c-friend"])
	}
	streams := func(b string) (out []string) {
		for _, l := range strings.Split(b, "<") {
			if strings.HasPrefix(l, "Stream ") {
				out = append(out, l)
			}
		}
		return out
	}

	b := get()
	st := streams(b)
	if len(st) != 2 || !strings.Contains(st[0], `codec="hevc"`) || !strings.Contains(st[1], `codec="eac3"`) {
		t.Fatalf("want the video and the English sound:\n%s", b)
	}
	if !strings.Contains(b, `decision="directplay"`) || strings.Contains(st[0], "decision=") {
		t.Errorf("direct play:\n%s", b)
	}

	for _, c := range []struct {
		name, video, audio string
		set                func(*Session)
	}{
		{"direct stream", "copy", "copy", func(ss *Session) { ss.Mode = ModeHLS }},
		{"sound converted", "copy", "transcode", func(ss *Session) { ss.AudioOut = "AAC" }},
		{"all converted", "transcode", "transcode", func(ss *Session) { ss.Mode, ss.VideoOut = ModeConvert, "H.264 1080p" }},
	} {
		mode(c.set)
		b = get()
		st = streams(b)
		if len(st) != 2 || !strings.Contains(st[0], `decision="`+c.video+`"`) || !strings.Contains(st[1], `decision="`+c.audio+`"`) ||
			!strings.Contains(b, "<TranscodeSession") {
			t.Errorf("%s:\n%s", c.name, b)
		}
	}
}

// The owner's names replace "Movies" and "TV Shows" wherever a library is
// named, and nothing a share or a pinned library goes by changes.
func TestLibraryNames(t *testing.T) {
	s := testServer()
	before := s.Sections()
	s.LibraryNames = func() (string, string) { return "On Demand Films", "" }
	after := s.Sections()
	if after[0].Title != "On Demand Films" || after[0].Key != before[0].Key || after[0].UUID != before[0].UUID {
		t.Errorf("sections: %+v, were %+v", after, before)
	}
	if s.tvName() != "TV Shows" {
		t.Errorf("an empty name should keep the default, got %q", s.tvName())
	}
	for _, path := range []string{"/library/sections", "/media/providers", "/library/sections/1/all", "/hubs/sections/1", "/library/metadata/1"} {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", "t")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if b := rec.Body.String(); !strings.Contains(b, "On Demand Films") || strings.Contains(b, `"Movies"`) {
			t.Errorf("%s does not use the name:\n%.600s", path, b)
		}
	}
}
