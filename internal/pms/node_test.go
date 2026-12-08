package pms

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestXMLUsesElementNamesAndPMSBooleans(t *testing.T) {
	req := httptest.NewRequest("GET", "/library/metadata/1", nil)
	req.Header.Set("X-Plex-Token", "test")
	rec := httptest.NewRecorder()
	testServer().Handler().ServeHTTP(rec, req)

	body := rec.Body.String()
	for _, want := range []string{`<?xml version="1.0" encoding="UTF-8"?>`, `<MediaContainer size="1"`,
		`<Video ratingKey="1"`, `<Media id="1"`, `<Part id="1"`, `accessible="1"`, `<Stream id="101"`,
		`tagline="If it doesn&#39;t scare you, you&#39;re already dead!"`} {
		if !strings.Contains(body, want) {
			t.Errorf("XML missing %q", want)
		}
	}
	if strings.Contains(body, `"Metadata"`) || strings.Contains(body, "true") {
		t.Errorf("XML leaked JSON forms:\n%s", body)
	}
}

func TestIdentityNeedsNoToken(t *testing.T) {
	h := testServer().Handler()
	for path, want := range map[string]int{"/identity": 200, "/library/sections": 401} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s without token: got %d, want %d", path, rec.Code, want)
		}
	}
}

// Plex apps ask for zero items to learn a library's size; without totalSize
// they show the library as empty (seen after leaving playback on Windows).
func TestSectionAllReportsTotalForSizeZero(t *testing.T) {
	req := httptest.NewRequest("GET", "/library/sections/1/all", nil)
	req.Header.Set("X-Plex-Token", "test")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Container-Start", "0")
	req.Header.Set("X-Plex-Container-Size", "0")
	rec := httptest.NewRecorder()
	testServer().Handler().ServeHTTP(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, `"totalSize":1`) || !strings.Contains(body, `"size":0`) {
		t.Errorf("want size 0 and totalSize 1, got %s", body)
	}
}
