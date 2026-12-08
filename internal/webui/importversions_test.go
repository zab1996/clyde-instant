package webui

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestParseClydeVersionsFormats(t *testing.T) {
	for name, raw := range map[string]string{
		"export": `{"versions": {"1080p": {"max_resolution": "1080p", "max_size_gb": null}, "4K": {"max_resolution": "2160p"}}}`,
		"config": `{"TMDB": {"api_key": "SECRET"}, "Scraping": {"versions": {"1080p": {"max_resolution": "1080p"}, "4K": {"max_resolution": "2160p"}}}}`,
		"bare":   `{"1080p": {"max_resolution": "1080p"}, "4K": {"max_resolution": "2160p", "resolution_wanted": "=="}}`,
	} {
		vs, err := parseClydeVersions([]byte(raw))
		if err != nil || len(vs) != 2 || vs["4K"].String("max_resolution", "") != "2160p" {
			t.Errorf("%s: %v, %v", name, vs, err)
		}
	}
	if _, err := parseClydeVersions([]byte(`{"TMDB": {"api_key": "x"}}`)); err == nil {
		t.Error("a file without Versions must be refused")
	}
}

func TestImportVersionsUploadAndReplace(t *testing.T) {
	_, app, h, cookie := newTest(t)
	app.versions["Old"] = map[string]any{"max_resolution": "720p"}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "all_versions.json")
	fw.Write([]byte(`{"versions": {"1080p": {"max_resolution": "1080p", "filter_out": ["CAM"]}, "4K": {"max_resolution": "2160p"}}}`))
	mw.WriteField("mode", "replace")
	mw.Close()
	req := httptest.NewRequest("POST", "/instant/versions/import", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", "http://example.com")
	req.Host = "example.com"
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	loc, _ := url.QueryUnescape(rec.Header().Get("Location"))
	if !strings.Contains(loc, "Imported 2") {
		t.Fatalf("redirect %s", loc)
	}
	if _, ok := app.versions["Old"]; ok {
		t.Error("replace should remove Versions not in the file")
	}
	if app.versions["4K"]["max_resolution"] != "2160p" || app.active != "1080p" {
		t.Errorf("versions %v, active %q", app.versions, app.active)
	}
}
