package fsutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteJSONReplacesAndIsPrivate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.json")
	for _, want := range []int{1, 2} {
		if err := WriteJSON(path, want); err != nil {
			t.Fatal(err)
		}
		var got int
		if err := ReadJSON(path, &got); err != nil || got != want {
			t.Fatalf("got %d, %v; want %d", got, err, want)
		}
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("mode: %v %v", st.Mode(), err)
	}
	if err := WriteJSON(path, func() {}); err == nil {
		t.Error("a value that cannot be written must fail")
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.tmp"))
	if len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}
