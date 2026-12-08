package stream

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// A client chooses its session id. Ending a session must only ever remove
// that session's own folder, in a folder the owner may use for more.
func TestSessionIDsCannotReachOtherFiles(t *testing.T) {
	clip := testClip(t)
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(keep, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", ".", "..", "../..", "!!"} {
		if err := m.Start(id, clip, Output{}, 0); err != nil {
			t.Fatal(err)
		}
		m.Stop(id)
		if !exists(keep) {
			t.Fatalf("stopping session %q removed another file", id)
		}
	}
}

func TestRepeatedStartLeavesNothingBehind(t *testing.T) {
	clip := testClip(t)
	dir := t.TempDir()
	m, err := NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if err := m.Start("s", clip, Output{}, 0); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	m.Close()
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("%d session folders left", len(left))
	}
}

func TestPrepareRemovesOnlyOldSessions(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{"hls-12345", "hls-notes", "dash-12345", "films"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := prepare(dir, "hls-"); err != nil {
		t.Fatal(err)
	}
	for d, want := range map[string]bool{"hls-12345": false, "hls-notes": true, "dash-12345": true, "films": true} {
		if got := exists(filepath.Join(dir, d)); got != want {
			t.Errorf("%s exists = %v, want %v", d, got, want)
		}
	}
}
