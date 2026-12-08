package diskcache

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestKeepsTheRecentlyUsedUnderItsSize(t *testing.T) {
	dir := t.TempDir()
	c, err := Open(dir, 30, 0)
	if err != nil {
		t.Fatal(err)
	}
	ten := func(b byte) []byte { return bytes.Repeat([]byte{b}, 10) }
	c.Put("a", ten('a'))
	c.Put("b", ten('b'))
	c.Put("c", ten('c'))
	if _, ok := c.Get("a"); !ok { // a is now the most recent
		t.Fatal("a is missing")
	}
	c.Put("d", ten('d')) // over 30 bytes: b goes
	if _, ok := c.Get("b"); ok {
		t.Error("b should be gone")
	}
	if got, _ := c.Get("d"); !bytes.Equal(got, ten('d')) {
		t.Errorf("d = %q", got)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	if len(files) != 3 || c.Used() != 30 {
		t.Errorf("%d files, %d bytes", len(files), c.Used())
	}
	c.Put("huge", make([]byte, 31))
	if _, ok := c.Get("huge"); ok {
		t.Error("larger than the cache: not kept")
	}

	// After a restart the same order holds: a and d were used last.
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(dir, name("c")), old, old)
	again, err := Open(dir, 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := again.Get("c"); ok {
		t.Error("c was used least and should have gone at the smaller size")
	}
	if _, ok := again.Get("a"); !ok {
		t.Error("a should still be there")
	}
}

func TestUnusedFilesGoAfterAWhile(t *testing.T) {
	dir := t.TempDir()
	c, err := Open(dir, 1000, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	c.Put("old", []byte("x"))
	c.Put("new", []byte("y"))
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(filepath.Join(dir, name("old")), old, old)
	again, err := Open(dir, 1000, 24*time.Hour) // a restart: the old one goes
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := again.Get("old"); ok {
		t.Error("unused for two days, kept")
	}
	again.Get("new")
	again.Expire(time.Now().Add(23 * time.Hour))
	if _, ok := again.Get("new"); !ok {
		t.Error("used within the day, dropped")
	}
	again.Expire(time.Now().Add(25 * time.Hour))
	if again.Used() != 0 {
		t.Errorf("%d bytes left after a day unused", again.Used())
	}
}
