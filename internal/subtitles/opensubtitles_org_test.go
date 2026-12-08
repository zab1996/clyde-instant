package subtitles

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/lang"
)

const srtSample = "1\n00:00:01,000 --> 00:00:02,000\nHello\n\n2\n00:00:03,000 --> 00:00:04,000\nThere\n\n3\n00:00:05,000 --> 00:00:06,000\nYou\n"

func xmlString(s string) string { return "<value><string>" + s + "</string></value>" }

func member(k, v string) string { return "<member><name>" + k + "</name>" + v + "</member>" }

// fakeOrg answers like opensubtitles.org; good is the login it accepts.
func fakeOrg(t *testing.T, good string, logins *[]string) *httptest.Server {
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	zw.Write([]byte(srtSample))
	zw.Close()
	file := base64.StdEncoding.EncodeToString(z.Bytes())
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b := string(body)
		reply := func(members ...string) {
			w.Write([]byte(`<?xml version="1.0"?><methodResponse><params><param><value><struct>` + strings.Join(members, "") + `</struct></value></param></params></methodResponse>`))
		}
		switch {
		case strings.Contains(b, "<methodName>LogIn<"):
			user := strings.SplitN(strings.SplitN(b, "<string>", 2)[1], "</string>", 2)[0]
			*logins = append(*logins, user)
			if user != "" && user != good {
				reply(member("status", xmlString("401 Unauthorized")), member("token", xmlString("")))
				return
			}
			reply(member("status", xmlString("200 OK")), member("token", xmlString("tok-"+user)))
		case strings.Contains(b, "SearchSubtitles"):
			if !strings.Contains(b, "<name>sublanguageid</name><value><string>eng</string>") || !strings.Contains(b, "<string>133093</string>") {
				t.Errorf("search: %s", b)
			}
			sub := func(id, format, iso, rel string) string {
				return `<value><struct>` + member("IDSubtitleFile", xmlString(id)) + member("SubFormat", xmlString(format)) +
					member("ISO639", xmlString(iso)) + member("MovieReleaseName", xmlString(rel)) + member("SubDownloadsCnt", xmlString("99")) +
					member("SubHearingImpaired", xmlString("1")) + member("SubSumCD", xmlString("1")) + `</struct></value>`
			}
			reply(member("status", xmlString("200 OK")), member("data", `<value><array><data>`+
				sub("1", "srt", "en", "The.Matrix.1999.1080p &amp; more")+sub("2", "sub", "en", "x")+sub("3", "srt", "fr", "y")+`</data></array></value>`))
		case strings.Contains(b, "DownloadSubtitles"):
			reply(member("status", xmlString("200 OK")), member("data", `<value><array><data><value><struct>`+
				member("idsubtitlefile", xmlString("1"))+member("data", "<value><base64>"+file+"</base64></value>")+`</struct></value></data></array></value>`))
		default:
			t.Errorf("unexpected call %s", b)
		}
	}))
}

func TestOpenSubtitlesOrg(t *testing.T) {
	en, _ := lang.Find("en")
	var logins []string
	srv := fakeOrg(t, "me", &logins)
	o := &OpenSubtitlesOrg{Username: "me", Password: "pw", URL: srv.URL}
	cs, err := o.Search(context.Background(), Query{IMDbID: "tt0133093"}, en)
	if err != nil || len(cs) != 1 || cs[0].Release != "The.Matrix.1999.1080p & more" || !cs[0].HI || cs[0].Downloads != 99 {
		t.Fatalf("%+v, %v", cs, err)
	}
	data, err := cs[0].fetch(context.Background())
	if err != nil || string(data) != srtSample {
		t.Fatalf("download: %q, %v", data, err)
	}
	if len(logins) != 1 {
		t.Errorf("logins %q: one session is enough", logins)
	}
	srv.Close()
	for _, user := range []string{"wrong", ""} {
		srv := fakeOrg(t, "me", &logins)
		if _, err := (&OpenSubtitlesOrg{Username: user, URL: srv.URL}).Search(context.Background(), Query{IMDbID: "tt0133093"}, en); err == nil {
			t.Errorf("login %q: searched anyway; signed out gives no real subtitles", user)
		}
		srv.Close()
	}
	srv = fakeOrg(t, "me", &logins)
	defer srv.Close()
	if err := (&OpenSubtitlesOrg{Username: "wrong", URL: srv.URL}).SignIn(context.Background()); err == nil {
		t.Error("the Test button must report a refused login")
	}
}

// Signed out, the site sends a notice instead of the subtitle: it must never
// be saved as one.
func TestVIPNoticeIsNotASubtitle(t *testing.T) {
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	zw.Write([]byte("1\n00:00:00,001 --> 04:00:00,003\nBecome OpenSubtitles.org VIP Member \nto get subtitles -> osdb.link/vip\n"))
	zw.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		reply := `<methodResponse><params><param><value><struct>` + member("status", xmlString("200 OK")) + member("token", xmlString("t"))
		if strings.Contains(string(b), "DownloadSubtitles") {
			reply += member("data", `<value><array><data><value><struct>`+member("data", "<value><base64>"+base64.StdEncoding.EncodeToString(z.Bytes())+"</base64></value>")+`</struct></value></data></array></value>`)
		}
		w.Write([]byte(reply + `</struct></value></param></params></methodResponse>`))
	}))
	defer srv.Close()
	o := &OpenSubtitlesOrg{Username: "me", URL: srv.URL}
	if _, err := o.download(context.Background(), "1"); !errors.Is(err, errQuota) {
		t.Fatalf("got %v, want the provider to stop", err)
	}
	if _, err := o.download(context.Background(), "2"); !errors.Is(err, errQuota) {
		t.Error("asked again after the notice")
	}
}
