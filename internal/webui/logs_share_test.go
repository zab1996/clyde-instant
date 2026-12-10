package webui

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/logbuf"
)

func TestSharedLogHidesPrivateValues(t *testing.T) {
	s, _, h, cookie := newTest(t)
	s.Logs = logbuf.New(100)
	s.Private = func() []string { return []string{"SERVERTOKENVALUE"} }
	addon := "eyJkZWJyaWQiOiJTRUNSRVRBRERPTiJ9"
	if err := s.Config.Update(func(c *config.Config) error {
		c.Keys = map[string]string{"torbox": "TORBOXKEYVALUE"}
		c.Usenet = []config.UsenetProvider{{ID: "u", Name: "N", Host: "news.example.com", Port: 563, Username: "usenetlogin", Password: "p&ss W^rd", Connections: 10, Enabled: true}}
		c.Indexers = []config.Indexer{{ID: "i", Name: "NZBGeek", URL: "https://api.example.com", APIKey: "INDEXERKEYVALUE", Enabled: true}}
		c.Scrapers = []config.Scraper{{ID: "s", Name: "Comet_1", Type: "stremio", URL: "https://comet.example.com/" + addon + "/manifest.json", Enabled: true}}
		c.Subs.Username, c.Subs.SubDLKey = "subslogin", "SUBDLKEYVALUE"
		c.Server.Publish = []string{"http://192.168.1.5:32450", "https://plex.myhome.example"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(s.Logs, nil))
	log.Info("resolved", "movie", "The Matrix", "release", "The.Matrix.1999.1080p-GRP")
	log.Warn("a", "err", "login usenetlogin with p&ss W^rd or "+url.QueryEscape("p&ss W^rd")+" TORBOXKEYVALUE INDEXERKEYVALUE SUBDLKEYVALUE subslogin SERVERTOKENVALUE")
	log.Warn("b", "err", "Get \"https://comet.example.com/"+addon+"/stream/movie/tt1.json\": EOF")
	log.Info("link", "url", "https://nexus-1.tb-cdn.io/dld/PERSONALLINK?token=UNKNOWNTOKEN", "addr", "203.0.113.77:4455")
	log.Info("published", "connections", "[http://192.168.1.5:32450 https://plex.myhome.example]")
	log.Warn("request", "query", "X-Plex-Device-Name=Janes-iPhone&X-Plex-Client-Identifier=CLIENTIDVALUE&session=SESSIONVALUE&X-Plex-Playback-Session-Id=PLAYBACKVALUE&url=https%3A%2F%2Fplex.tv%2Fusers%2FAVATARID%2Favatar&by=jane%40mail.example")
	log.Warn("ipv6", "addr", "2001:db8:1:2:3:4:5:6")

	var got string
	paste := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		io.WriteString(w, "http://"+r.Host+"/SomeWords\n")
	}))
	defer paste.Close()
	s.PasteSite = paste.URL + "/"
	rec := post(t, h, cookie, "/instant/logs/share", url.Values{})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "/SomeWords") {
		t.Fatalf("share: %d %s", rec.Code, rec.Body.String())
	}
	for _, secret := range []string{"TORBOXKEYVALUE", "usenetlogin", "p&ss", "p%26ss", "W^rd", "INDEXERKEYVALUE", "SUBDLKEYVALUE", "subslogin",
		"SERVERTOKENVALUE", addon, "PERSONALLINK", "UNKNOWNTOKEN", "203.0.113.77", "myhome", "Janes-iPhone", "CLIENTIDVALUE", "SESSIONVALUE", "PLAYBACKVALUE", "AVATARID", "jane", "2001:db8"} {
		if strings.Contains(got, secret) {
			t.Errorf("the shared log shows %q", secret)
		}
	}
	for _, useful := range []string{"The.Matrix.1999.1080p-GRP", "192.168.1.5", "news.example.com", "Indexer: NZBGeek", "tb-cdn.io", `Active Version "1080p"`} {
		if !strings.Contains(got, useful) {
			t.Errorf("the shared log lacks %q", useful)
		}
	}
	if t.Failed() {
		t.Log(got)
	}
	if get200(t, h, cookie, "/instant/logs?download=1") == "" || !strings.Contains(get200(t, h, cookie, "/instant/logs/share"), "The.Matrix") {
		t.Error("download and preview should show the shared text")
	}
}

func TestShareReportsARefusal(t *testing.T) {
	s, _, h, cookie := newTest(t)
	paste := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "<b>busy</b>", 503) }))
	defer paste.Close()
	s.PasteSite = paste.URL + "/"
	if rec := post(t, h, cookie, "/instant/logs/share", url.Values{}); rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "HTTP 503") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

// Share logs sends every line the ring keeps (20000 live), more than the
// Logs page shows.
func TestShareSendsEveryLine(t *testing.T) {
	s, _, h, cookie := newTest(t)
	s.Logs = logbuf.New(PageLines + 1000)
	log := slog.New(slog.NewTextHandler(s.Logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	for i := range PageLines + 1000 {
		log.Debug("line", "n", i)
	}
	var got string
	paste := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		io.WriteString(w, "http://"+r.Host+"/SomeWords\n")
	}))
	defer paste.Close()
	s.PasteSite = paste.URL + "/"
	post(t, h, cookie, "/instant/logs/share", url.Values{})
	if n := strings.Count(got, " line n="); n != PageLines+1000 {
		t.Errorf("shared %d lines", n)
	}
	var page struct{ Lines []logbuf.Line }
	if err := json.Unmarshal([]byte(get200(t, h, cookie, "/instant/logs?format=json&level=debug")), &page); err != nil || len(page.Lines) != PageLines {
		t.Errorf("the page shows %d lines (%v)", len(page.Lines), err)
	}
}
