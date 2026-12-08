package webui

import (
	"bytes"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackupRoundTrip(t *testing.T) {
	s, _, h, cookie := newTest(t)
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(s.DataDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("watch.json", `{"1":"old"}`)
	write("budget.json", `{}`) // not part of a backup

	req := httptest.NewRequest("GET", "/instant/backup", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	zipped := rec.Body.Bytes()
	files, err := readBackup(zipped)
	if err != nil || files["config.json"] == nil || files["watch.json"] == nil || files["budget.json"] != nil {
		t.Fatalf("backup holds %v: %v", keys(files), err)
	}

	// Things change; the backup is restored and applied at the next start.
	write("watch.json", `{"1":"new"}`)
	restarted := false
	s.Restart = func() { restarted = true }
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "b.zip")
	_, _ = fw.Write(zipped)
	_ = mw.Close()
	req = httptest.NewRequest("POST", "/instant/backup/restore", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", "http://example.com")
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !restarted || !strings.Contains(rec.Header().Get("Location"), "Restoring") {
		t.Fatalf("restore: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if ok, err := ApplyRestore(s.DataDir); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if b, _ := os.ReadFile(filepath.Join(s.DataDir, "watch.json")); string(b) != `{"1":"old"}` {
		t.Errorf("watch.json = %s", b)
	}
	kept, _ := filepath.Glob(filepath.Join(s.DataDir, "before-restore-*", "watch.json"))
	if len(kept) != 1 {
		t.Error("the replaced files were not kept")
	}
	if ok, _ := ApplyRestore(s.DataDir); ok {
		t.Error("applied twice")
	}
	if _, err := readBackup([]byte("not a zip")); err == nil {
		t.Error("garbage accepted")
	}
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
