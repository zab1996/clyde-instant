package markers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

func TestChaptersAndFinal(t *testing.T) {
	info := &catalog.MediaInfo{DurationMs: 600000, Chapters: []catalog.Chapter{
		{Title: "Chapter 01", StartMs: 0, EndMs: 60000},
		{Title: "Opening", StartMs: 60000, EndMs: 150000},
		{Title: "Chapter 03", StartMs: 150000, EndMs: 540000},
		{Title: "End Credits", StartMs: 540000, EndMs: 599500},
	}}
	got := New().For(context.Background(), 0, info)
	if len(got) != 2 || got[0].Type != "intro" || got[0].StartMs != 60000 ||
		got[1].Type != "credits" || got[1].EndMs != 600000 || !got[1].Final || got[0].Final {
		t.Errorf("markers = %+v", got)
	}
}

func TestTheIntroDBShift(t *testing.T) {
	var q string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.RawQuery
		fmt.Fprint(w, `{"group_duration_ms": 7200000, "intro": [{"start_ms": 30000, "end_ms": 90000, "confidence": 0.8}, {"start_ms": 0, "end_ms": 5000, "confidence": 0.1}],
			"credits": [{"start_ms": 6900000}]}`)
	}))
	defer ts.Close()
	s := New()
	s.BaseURL = ts.URL
	// This release is 4 s longer (a studio logo): credits move, intro stays.
	got := s.For(context.Background(), 27205, &catalog.MediaInfo{DurationMs: 7204000})
	if len(got) != 2 || got[0].StartMs != 30000 || got[1].StartMs != 6904000 || got[1].EndMs != 7204000 || !got[1].Final {
		t.Errorf("markers = %+v (query %s)", got, q)
	}
	// A cut 20 minutes longer is not timed by these markers.
	if got := s.For(context.Background(), 27205, &catalog.MediaInfo{DurationMs: 8400000}); len(got) != 0 {
		t.Errorf("different cut got %+v", got)
	}
	if got := s.For(context.Background(), 1, &catalog.MediaInfo{Placeholder: true, DurationMs: 1}); got != nil {
		t.Errorf("placeholder got %+v", got)
	}
}
