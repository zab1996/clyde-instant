package webui

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/zab1996/clyde-instant/internal/fsutil"
)

// BackupFiles are the data-folder files a backup holds: settings and keys,
// Versions, the server's Plex identity, watch history and pins. Caches are
// left out; they fill again by themselves.
var BackupFiles = []string{"config.json", "versions.json", "settings.json", "state.json", "watch.json", "pins.json", "catalog.json"}

// RestoreDir is where a restore waits, inside the data folder, until the
// next start puts it in place (ApplyRestore).
const RestoreDir = "restore-pending"

const backupManifest = "clyde-instant-backup.json"

// backupDownload sends the backup as a zip.
func (s *Server) backupDownload(w http.ResponseWriter, r *http.Request) {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	var names []string
	for _, name := range BackupFiles {
		b, err := os.ReadFile(filepath.Join(s.DataDir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		f, err := z.Create(name)
		if err == nil {
			_, err = f.Write(b)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		names = append(names, name)
	}
	man, _ := json.MarshalIndent(map[string]any{"app": "clyde-instant", "version": AppVersion, "created": time.Now().UTC(), "files": names}, "", "  ")
	if f, err := z.Create(backupManifest); err == nil {
		_, _ = f.Write(man)
	}
	if err := z.Close(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="clyde-instant-backup-%s.zip"`, time.Now().Format("20060102-1504")))
	_, _ = w.Write(buf.Bytes())
}

// backupRestore checks an uploaded backup, stages it and restarts.
func (s *Server) backupRestore(w http.ResponseWriter, r *http.Request) {
	page := prefix + "/settings?section=backup"
	f, _, err := r.FormFile("file")
	if err != nil {
		back(w, r, page, "Not restored: choose a backup file")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 64<<20))
	if err != nil {
		back(w, r, page, "Not restored: "+err.Error())
		return
	}
	files, err := readBackup(data)
	if err != nil {
		back(w, r, page, "Not restored: "+err.Error())
		return
	}
	dir := filepath.Join(s.DataDir, RestoreDir)
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		back(w, r, page, "Not restored: "+err.Error())
		return
	}
	for name, b := range files {
		if err := fsutil.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			_ = os.RemoveAll(dir)
			back(w, r, page, "Not restored: "+err.Error())
			return
		}
	}
	if s.Restart == nil {
		back(w, r, page, "Backup checked and staged: restart Clyde Instant to finish restoring")
		return
	}
	s.Restart()
	back(w, r, page, "Restoring: Clyde Instant is restarting with the backup (Docker starts it again by itself; without Docker, start it again). Reload in a few seconds.")
}

// readBackup returns the files of a backup zip, each checked to be JSON.
func readBackup(data []byte) (map[string][]byte, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, errors.New("this is not a Clyde Instant backup (not a zip file)")
	}
	allowed := map[string]bool{}
	for _, n := range BackupFiles {
		allowed[n] = true
	}
	out := map[string][]byte{}
	manifest := false
	for _, zf := range z.File {
		if zf.Name == backupManifest {
			manifest = true
			continue
		}
		if !allowed[zf.Name] {
			continue
		}
		rc, err := zf.Open()
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(rc, 32<<20))
		rc.Close()
		if err != nil {
			return nil, err
		}
		if !json.Valid(b) {
			return nil, fmt.Errorf("%s in the backup is damaged", zf.Name)
		}
		out[zf.Name] = b
	}
	if !manifest || out["config.json"] == nil {
		return nil, errors.New("this is not a Clyde Instant backup")
	}
	return out, nil
}

// ApplyRestore puts a staged restore in place; call it at start, before
// anything is read from the data folder. The files it replaces are kept in
// a folder named after the time.
func ApplyRestore(dataDir string) (bool, error) {
	dir := filepath.Join(dataDir, RestoreDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	keep := filepath.Join(dataDir, "before-restore-"+time.Now().Format("20060102-150405"))
	if err := os.MkdirAll(keep, 0o700); err != nil {
		return false, err
	}
	for _, name := range BackupFiles {
		old := filepath.Join(dataDir, name)
		if b, err := os.ReadFile(old); err == nil {
			if err := fsutil.WriteFile(filepath.Join(keep, name), b, 0o600); err != nil {
				return false, err
			}
		}
	}
	for _, e := range entries {
		name := e.Name()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return false, err
		}
		if err := fsutil.WriteFile(filepath.Join(dataDir, name), b, 0o600); err != nil {
			return false, err
		}
	}
	// Web sign-ins belong to the owner the restored server had.
	_ = os.Remove(filepath.Join(dataDir, "ui_sessions.json"))
	return true, os.RemoveAll(dir)
}
