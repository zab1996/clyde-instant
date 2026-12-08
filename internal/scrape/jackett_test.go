package scrape

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// Two episodes of a season search the season once: its answer is the same.
func TestJackettAsksTheSeasonOnce(t *testing.T) {
	var mu sync.Mutex
	asked := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("Query")
		mu.Lock()
		asked[q]++
		mu.Unlock()
		fmt.Fprintf(w, `{"Results":[{"Title":%q,"Size":1073741824,"InfoHash":"%040d"}]}`, q, len(q))
	}))
	defer srv.Close()
	j := &Jackett{Instance: "Jackett_1", URL: srv.URL}
	for ep := 1; ep <= 2; ep++ {
		rs, err := j.Search(context.Background(), Query{Title: "Show", Season: 1, Episode: ep})
		if err != nil || len(rs) != 2 {
			t.Fatalf("episode %d: %v, %v", ep, rs, err)
		}
	}
	if asked["Show S01"] != 1 || asked["Show S01E01"] != 1 || asked["Show S01E02"] != 1 {
		t.Errorf("asked %v", asked)
	}
}
