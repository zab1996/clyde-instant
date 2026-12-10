package pms

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// macClip is a 10-bit HEVC file, what Stormy's Mac could not decode.
func macClip(t *testing.T) (*Server, string) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	src := filepath.Join(t.TempDir(), "hevc.mkv")
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "14", "-c:v", "libx265", "-preset", "ultrafast",
		"-pix_fmt", "yuv420p10le", "-x265-params", "log-level=error", "-c:a", "eac3", src).CombinedOutput(); err != nil {
		t.Skipf("no libx265: %v %s", err, out)
	}
	info, err := catalog.Probe(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	m := &catalog.Movie{ID: 1, TMDBID: 1, Title: "Clip", Year: 2020}
	m.SetStream(src, info)
	s := testServer()
	s.Catalog = catalog.New(m)
	s.DirectPlayOnly = func() bool { return false }
	return s, src
}

func macGet(s *Server, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("X-Plex-Token", "t")
	req.Header.Set("X-Plex-Product", "Plex for Mac")
	req.Header.Set("X-Plex-Platform", "macOS")
	req.Header.Set("X-Plex-Client-Identifier", "mac1")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// Plex for Mac asks again with directPlay=1 after the viewer lowers the
// quality: it must get a conversion, as Matroska over HTTP (protocol=http),
// and the stream must play from where it was asked, also after a seek.
func TestPlexForMacLowerQualityConverts(t *testing.T) {
	s, _ := macClip(t)
	base := "/video/:/transcode/universal/decision?path=%2Flibrary%2Fmetadata%2F1&session=m1&protocol=http&directPlay=1&directStream=1&directStreamAudio=1"
	if b := macGet(s, base).Body.String(); !strings.Contains(b, `generalDecisionCode="1000"`) {
		t.Fatalf("at Original quality the Mac direct plays: %s", b)
	}
	b := macGet(s, base+"&maxVideoBitrate=300&videoResolution=640x360").Body.String()
	for _, want := range []string{`generalDecisionCode="1001"`, `decision="transcode"`, `container="mkv"`, `videoCodec="h264"`, `location="direct"`} {
		if !strings.Contains(b, want) {
			t.Errorf("decision lacks %s:\n%s", want, b)
		}
	}
	if strings.Contains(b, `protocol="`) {
		t.Errorf("a desktop app's Matroska stream carries no protocol, as from PMS:\n%s", b)
	}
	start := "/video/:/transcode/universal/start?path=%2Flibrary%2Fmetadata%2F1&session=m1&protocol=http&directPlay=1&maxVideoBitrate=300&videoResolution=640x360"
	for _, at := range []string{"0", "8"} {
		rec := macGet(s, start+"&offset="+at)
		if rec.Code != 200 || rec.Header().Get("Content-Type") != "video/x-matroska" || rec.Body.Len() < 10_000 {
			t.Fatalf("offset %s: %d %q %d bytes", at, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
		}
		f := filepath.Join(t.TempDir(), "out.mkv")
		os.WriteFile(f, rec.Body.Bytes(), 0o644)
		out, _ := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name,height", "-show_entries", "format=duration", "-of", "csv=p=0", f).Output()
		got := strings.Fields(string(out))
		if len(got) < 3 || !strings.HasPrefix(got[0], "h264,") {
			t.Errorf("offset %s: streams %v", at, got)
		}
	}
	// A byte range past the start cannot continue an encoder's stream.
	req := httptest.NewRequest("GET", start, nil)
	req.Header.Set("X-Plex-Token", "t")
	req.Header.Set("Range", "bytes=5000-")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != 416 {
		t.Errorf("range: %d", rec.Code)
	}
}

// A limit the app declared (HEVC up to 8-bit) is kept even when it asks for
// direct play; with Direct play only on, the original is sent as before.
func TestDeclaredLimitConvertsDespiteDirectPlay(t *testing.T) {
	s, _ := macClip(t)
	extra := "add-limitation(scope=videoCodec&scopeName=hevc&type=upperBound&name=video.bitDepth&value=8)"
	q := "/video/:/transcode/universal/decision?path=%2Flibrary%2Fmetadata%2F1&session=m2&protocol=http&directPlay=1&directStream=1&X-Plex-Client-Profile-Extra=" + strings.NewReplacer("(", "%28", ")", "%29", "=", "%3D", "&", "%26").Replace(extra)
	if b := macGet(s, q).Body.String(); !strings.Contains(b, `generalDecisionCode="1001"`) {
		t.Errorf("declared 8-bit limit ignored:\n%s", b)
	}
	// Limits on what a conversion writes say nothing about direct play.
	target := strings.NewReplacer("(", "%28", ")", "%29", "=", "%3D", "&", "%26").Replace(extra[:len(extra)-1] + "&protocol=hls)")
	if b := macGet(s, strings.Replace(q, "session=m2", "session=m3", 1)[:strings.Index(q, "&X-Plex-Client")]+"&X-Plex-Client-Profile-Extra="+target).Body.String(); !strings.Contains(b, `generalDecisionCode="1000"`) {
		t.Errorf("a conversion-target limit stopped direct play:\n%s", b)
	}
	s.DirectPlayOnly = func() bool { return true }
	if b := macGet(s, strings.Replace(q, "session=m2", "session=m4", 1)).Body.String(); !strings.Contains(b, `generalDecisionCode="1000"`) {
		t.Errorf("direct play only must direct play:\n%s", b)
	}
}
