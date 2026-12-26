package pms

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/stream"
)

// Stormy, 0.1.2: English subtitles of the file's own picked on Plex for Roku
// showed nothing; a downloaded Spanish one did. The Roku re-asks as an HLS
// direct stream with subtitles=auto and needs a key to fetch the track
// from, as it gets for downloaded ones. Picked in a 4K file it asks for a
// Matroska stream at start.mkv, which was not answered at all.
func TestRokuFileSubtitle(t *testing.T) {
	s := testServer()
	s.DirectPlayOnly = func() bool { return false }
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	m.SetStream("http://x/a.mkv", releaseInfo("eng", "ara"))
	s.Catalog = catalog.New(m)
	s.SubtitleOn = func(context.Context, string) string { return "en" }
	read := 0
	s.ExtractSubtitle = func(_ context.Context, file string, index int) ([]byte, error) {
		read++
		if file != "http://x/a.mkv" || index != 2 {
			t.Errorf("read %s track %d", file, index)
		}
		return []byte("1\n00:00:01,000 --> 00:00:02,500\nFrom the file\n"), nil
	}
	roku := []string{"X-Plex-Product", "Plex for Roku", "X-Plex-Platform", "Roku"}
	selected := func(protocol string) string {
		body := get(s, "/video/:/transcode/universal/decision?path=%2Flibrary%2Fmetadata%2F1&protocol="+protocol+
			"&directPlay=0&directStream=1&subtitles=auto&session=x", "t", roku...).Body.String()
		for _, l := range streamTags(body) {
			if strings.Contains(l, `selected="1"`) {
				return l
			}
		}
		t.Fatalf("%s: nothing selected:\n%s", protocol, body)
		return ""
	}
	key := fmt.Sprintf("/library/streams/%d", 100+3) // the third stream
	l := selected("hls")
	for _, want := range []string{`location="sidecar"`, `key="` + key + `"`, `format="srt"`, `languageCode="eng"`} {
		if !strings.Contains(l, want) {
			t.Errorf("hls row lacks %s: %s", want, l)
		}
	}
	if strings.Contains(l, "index=") {
		t.Errorf("hls row keeps its index: %s", l)
	}
	rec := get(s, key+"?format=webvtt", "t", roku...)
	if rec.Code != 200 || rec.Body.String() != "WEBVTT\n\n00:00:01.000 --> 00:00:02.500\nFrom the file\n\n" {
		t.Errorf("read out of the file: %d %q", rec.Code, rec.Body.String())
	}
	get(s, key, "t", roku...)
	if read != 1 {
		t.Errorf("file read %d times, want once", read)
	}

	// Matroska: the track goes into the stream.
	l = selected("http")
	if !strings.Contains(l, `location="segments-av"`) || strings.Contains(l, "key=") {
		t.Errorf("http row: %s", l)
	}
	s.DirectPlayOnly = func() bool { return true } // answered without starting ffmpeg
	if rec := get(s, "/video/:/transcode/universal/start.mkv?path=%2Flibrary%2Fmetadata%2F1", "t", roku...); rec.Code != 403 {
		t.Errorf("start.mkv: %d, want this server's direct-play-only refusal", rec.Code)
	}
	args := strings.Join(stream.MatroskaArgs("http://x/a.mkv", stream.Output{CopySub: 2}, 0, false), " ")
	if !strings.Contains(args, "-map 0:2 -c:s copy") {
		t.Errorf("matroska args: %s", args)
	}
}

// A downloaded subtitle in the track's language is given instead of reading
// the whole file.
func TestRokuFileSubtitleFromDownload(t *testing.T) {
	s := testServer()
	s.DirectPlayOnly = func() bool { return false }
	m := &catalog.Movie{ID: 1, Title: "Film", Year: 2020}
	m.SetStream("http://x/a.mkv", releaseInfo("eng"))
	s.Catalog = catalog.New(m)
	s.ExtractSubtitle = func(context.Context, string, int) ([]byte, error) {
		t.Error("file read with a downloaded subtitle in its language")
		return nil, nil
	}
	path := filepath.Join(t.TempDir(), "en.srt")
	os.WriteFile(path, []byte("1\n00:00:01,000 --> 00:00:02,500\nDownloaded\n"), 0o644)
	m.SetSidecars([]catalog.Sidecar{{Language: "en", Code2: "eng", Name: "English", Path: path}})
	roku := []string{"X-Plex-Product", "Plex for Roku", "X-Plex-Platform", "Roku"}
	if rec := put(s, fmt.Sprintf("/library/parts/1?subtitleStreamID=%d", childID(m, 3)), "t", roku...); rec.Code != 200 {
		t.Fatalf("pick: %d", rec.Code)
	}
	if rec := get(s, "/library/streams/103", "t", roku...); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Downloaded") {
		t.Errorf("%d %q", rec.Code, rec.Body.String())
	}
}

func put(s *Server, path, token string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("PUT", path, nil)
	req.Header.Set("X-Plex-Token", token)
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}
