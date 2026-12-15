package logbuf

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A restart (an update) must not empty the Logs page: Stormy's shared log
// after an update held 90 seconds and none of the plays he was asked about.
func TestLinesOutliveARestart(t *testing.T) {
	dir := t.TempDir()
	r := New(5)
	if err := r.Persist(dir); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 7; i++ {
		fmt.Fprintf(r, "time=2026-12-15T10:00:0%dZ level=INFO msg=line n=%d\n", i, i)
	}
	fmt.Fprintf(r, "time=2026-12-15T10:00:09Z level=WARN msg=req url=\"/x?X-Plex-Token=secret123\"\n")

	again := New(5)
	if err := again.Persist(dir); err != nil {
		t.Fatal(err)
	}
	lines, _ := again.Query(0, "", "", 0)
	if len(lines) != 5 || !strings.Contains(lines[0].Text, "n=4") || lines[4].Level != "WARN" {
		t.Fatalf("after restart: %+v", lines)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "clyde-instant.log"))
	if strings.Contains(string(raw), "secret123") {
		t.Fatal("a token reached the log file")
	}
	fmt.Fprintf(again, "time=2026-12-15T10:01:00Z level=INFO msg=after\n")
	if lines, _ := again.Query(0, "", "after", 0); len(lines) != 1 {
		t.Fatal("new lines not kept after reloading")
	}
}

// The file moves aside when full; the newest lines come from both files.
func TestLogFileRotates(t *testing.T) {
	dir := t.TempDir()
	r := New(100000)
	if err := r.Persist(dir); err != nil {
		t.Fatal(err)
	}
	pad := strings.Repeat("x", 1000)
	n := MaxFileBytes/1000 + 50
	for i := 0; i < n; i++ {
		fmt.Fprintf(r, "level=INFO msg=l i=%d %s\n", i, pad)
	}
	path := filepath.Join(dir, "clyde-instant.log")
	cur, err1 := os.Stat(path)
	old, err2 := os.Stat(path + ".1")
	if err1 != nil || err2 != nil || cur.Size() > MaxFileBytes || old.Size() > MaxFileBytes {
		t.Fatalf("rotation: %v %v", err1, err2)
	}
	again := New(100000)
	again.Persist(dir)
	lines, _ := again.Query(0, "", "", 0)
	if len(lines) != n || !strings.Contains(lines[len(lines)-1].Text, fmt.Sprintf("i=%d ", n-1)) {
		t.Fatalf("reloaded %d of %d", len(lines), n)
	}
}
