package tmdb

import (
	"crypto/sha1"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/fsutil"
)

// Details of a title change rarely; keeping them on disk makes a restart
// cheap instead of looking up every row's titles again. Airing shows gain
// episodes, so series and seasons are kept for less time.
var detailPath = regexp.MustCompile(`^/(movie|tv)/\d+(/season/\d+)?$`)

func detailTTL(path string) time.Duration {
	switch {
	case strings.Contains(path, "/season/"):
		return 12 * time.Hour
	case strings.HasPrefix(path, "/tv/"):
		return 24 * time.Hour
	}
	return 3 * 24 * time.Hour
}

// SetCacheDir turns on the disk cache of title details (movie, series,
// season) in dir and drops entries older than a month.
func (c *Client) SetCacheDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	c.dir = dir
	go func() {
		old := time.Now().AddDate(0, -1, 0)
		files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
		for _, f := range files {
			if fi, err := os.Stat(f); err == nil && fi.ModTime().Before(old) {
				_ = os.Remove(f)
			}
		}
	}()
	return nil
}

func (c *Client) cacheFile(path, query string) string {
	if c.dir == "" || !detailPath.MatchString(path) {
		return ""
	}
	sum := sha1.Sum([]byte(path + "?" + query))
	return filepath.Join(c.dir, hex.EncodeToString(sum[:])+".json")
}

func (c *Client) cached(file, path string) []byte {
	if file == "" {
		return nil
	}
	fi, err := os.Stat(file)
	if err != nil || time.Since(fi.ModTime()) > detailTTL(path) {
		return nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	return b
}

func (c *Client) store(file string, body []byte) {
	if file == "" {
		return
	}
	if err := fsutil.WriteFile(file, body, 0o644); err != nil {
		slog.Debug("tmdb answer not cached", "err", err)
	}
}
