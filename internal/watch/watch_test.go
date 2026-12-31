package watch

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProgressAndWatched(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watch.json")
	s, err := Open(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	s.Progress(1, 1, 30_000, 3_000_000, 0, "playing") // too early to resume
	if st := s.Get(1, 1); st.OffsetMs != 0 || st.LastViewedAt == 0 {
		t.Errorf("early: %+v", st)
	}
	s.Progress(1, 1, 600_000, 3_000_000, 0, "paused")
	if got := s.InProgress(1); len(got) != 1 || got[0].OffsetMs != 600_000 {
		t.Errorf("in progress: %+v", got)
	}
	for _, off := range []int64{2_750_000, 2_800_000, 2_900_000} { // past 90%, reported repeatedly
		s.Progress(1, 1, off, 3_000_000, 0, "playing")
	}
	if st := s.Get(1, 1); st.ViewCount != 1 || st.OffsetMs != 0 {
		t.Errorf("watched: %+v", st)
	}
	s.Progress(1, 1, 2_950_000, 3_000_000, 0, "stopped")
	if len(s.InProgress(1)) != 0 || len(s.RecentlyWatched(1)) != 1 {
		t.Error("lists after watching")
	}
	s.Scrobble(1, 2, 3)
	s.Unscrobble(1, 3)
	if s.Get(1, 2).ViewCount != 1 || s.Get(1, 3).ViewCount != 0 {
		t.Error("scrobble")
	}
	again, err := Open(path, 1)
	if err != nil || again.Get(1, 1).ViewCount != 1 || again.Get(1, 2).ViewCount != 1 {
		t.Errorf("reload: %v %+v", err, again.Get(1, 1))
	}
}

func TestViewersSeparate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watch.json")
	s, _ := Open(path, 1)
	s.Progress(1, 10, 600_000, 3_000_000, 0, "stopped")
	if s.Get(2, 10).OffsetMs != 0 || len(s.InProgress(2)) != 0 {
		t.Error("viewer 2 sees viewer 1's progress")
	}
	s.Scrobble(2, 10)
	if s.Get(1, 10).ViewCount != 0 || s.Get(1, 10).OffsetMs != 600_000 {
		t.Error("viewer 2's scrobble changed viewer 1")
	}
}

func TestLegacyFileBecomesOwners(t *testing.T) {
	path := filepath.Join(t.TempDir(), "watch.json")
	os.WriteFile(path, []byte(`{"10":{"offset_ms":600000,"view_count":0}}`), 0o600)
	s, err := Open(path, 42)
	if err != nil || s.Get(42, 10).OffsetMs != 600000 {
		t.Errorf("legacy: %v %+v", err, s.Get(42, 10))
	}
}
