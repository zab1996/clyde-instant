package pms

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// /library/search, as Plezy and newer Plex apps ask it.
func TestLibrarySearch(t *testing.T) {
	s := testServer()
	s.TV = fakeTV{&catalog.Show{ID: 2000001, TMDBID: 1396, Title: "Breaking Bad", Year: 2008}}
	h := s.Handler()
	get := func(path, accept string) (int, string) {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Plex-Token", "t")
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	code, body := get("/library/search?query=night&limit=100&searchTypes=movies%2Ctv%2Cmusic&includeCollections=1", "application/json")
	if code != 200 {
		t.Fatalf("HTTP %d: %s", code, body)
	}
	var doc struct {
		MediaContainer struct {
			Size         int `json:"size"`
			SearchResult []struct {
				Score    float64 `json:"score"`
				Metadata struct {
					Title string `json:"title"`
					Type  string `json:"type"`
				} `json:"Metadata"`
			} `json:"SearchResult"`
		} `json:"MediaContainer"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("%v\n%s", err, body)
	}
	// (the fake TV source answers every query with its show)
	if mc := doc.MediaContainer; mc.Size != len(mc.SearchResult) || len(mc.SearchResult) == 0 ||
		mc.SearchResult[0].Metadata.Title != "Night of the Living Dead" || mc.SearchResult[0].Score <= 0 {
		t.Errorf("got %+v", mc)
	}
	_, body = get("/library/search?query=breaking&searchTypes=tv", "")
	if !strings.Contains(body, `<SearchResult score=`) || !strings.Contains(body, `title="Breaking Bad"`) {
		t.Errorf("tv search:\n%s", body)
	}
	if _, body = get("/library/search?query=night&searchTypes=tv", ""); strings.Contains(body, "Night of the Living Dead") {
		t.Error("a TV-only search lists movies")
	}
	for _, p := range []string{"/library/sections/1/sorts", "/library/sections/1/filters"} {
		if code, _ := get(p, ""); code != 200 {
			t.Errorf("%s: HTTP %d", p, code)
		}
	}
}
