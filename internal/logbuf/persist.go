package logbuf

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// Lines are also kept on disk, so a restart or an update does not empty
// the Logs page and shared logs: each line is appended to a file, which
// moves aside to ".1" when it reaches MaxFileBytes (one old file kept), and
// the newest lines of both are read back at start.
const MaxFileBytes = 8 << 20

// Persist loads the lines saved in dir (newest Max) and appends new ones
// there from now on.
func (r *Ring) Persist(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, "clyde-instant.log")
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range []string{path + ".1", path} {
		r.load(p)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	st, _ := f.Stat()
	r.file, r.path = f, path
	if st != nil {
		r.fileBytes = st.Size()
	}
	return nil
}

// load adds a saved file's lines (already redacted when written).
func (r *Ring) load(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if line := sc.Text(); strings.TrimSpace(line) != "" {
			r.add(line)
		}
	}
}

// save appends one line to the file, moving it aside when full. Called
// with r.mu held. A failed write is dropped: logging must not stop the app.
func (r *Ring) save(line string) {
	if r.file == nil {
		return
	}
	if r.fileBytes+int64(len(line))+1 > MaxFileBytes {
		r.file.Close()
		os.Rename(r.path, r.path+".1")
		f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			r.file = nil
			return
		}
		r.file, r.fileBytes = f, 0
	}
	n, _ := r.file.WriteString(line + "\n")
	r.fileBytes += int64(n)
}
