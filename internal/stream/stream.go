// Package stream repackages a media file for clients that cannot play it as
// it is.
//
// Browsers (Plex Web) cannot open MKV, so they ask for DASH or HLS: the same
// audio and video copied into short segments by ffmpeg (-c copy), never
// re-encoded. Manager serves DASH, HLS serves HLS.
package stream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/redact"
)

const (
	waitTimeout = 30 * time.Second
	idleTimeout = 2 * time.Minute
)

// ErrNoSession means the session was never opened, or has ended.
var ErrNoSession = errors.New("no such transcode session")

// prepare makes dir and removes the session folders a crash left in it.
// Only names os.MkdirTemp gives them (prefix and digits) are touched: the
// owner chooses dir.
func prepare(dir, prefix string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	old, _ := filepath.Glob(filepath.Join(dir, prefix+"*"))
	for _, d := range old {
		if strings.Trim(strings.TrimPrefix(filepath.Base(d), prefix), "0123456789") == "" {
			_ = os.RemoveAll(d)
		}
	}
	return nil
}

// ffmpegLog puts ffmpeg's messages in the log, links shortened: they quote
// the input, which can hold a debrid token.
type ffmpegLog struct{}

func (*ffmpegLog) Write(p []byte) (int, error) {
	for line := range bytes.Lines(p) {
		if msg := strings.TrimSpace(string(line)); msg != "" {
			slog.Warn("ffmpeg", "message", redact.Links(msg))
		}
	}
	return len(p), nil
}

// logName is a file's name for logs: a link's query (which can hold a
// debrid token) is dropped.
func logName(file string) string {
	if i := strings.IndexByte(file, '?'); i >= 0 {
		file = file[:i]
	}
	return filepath.Base(file)
}

// waitSegment waits until path is complete: ffmpeg has started the following
// segment, or ffmpeg has finished.
func waitSegment(ctx context.Context, path, next string, done chan struct{}) error {
	deadline := time.NewTimer(waitTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if exists(next) {
			return nil
		}
		select {
		case <-done:
			if exists(path) {
				return nil
			}
			return fmt.Errorf("%s was never written", filepath.Base(path))
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("timed out waiting for %s", filepath.Base(path))
		case <-tick.C:
		}
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Audio is the sound track of a session.
type Audio struct {
	Index    int  // the stream's number in the file; 0: its first audio track
	Convert  bool // to AAC, for a browser that cannot decode it
	Channels int  // the track's, when converting
}

// MaxChannels is the most a converted track has: 7.1 becomes 5.1.
const MaxChannels = 6

// args picks the tracks and says how they are written: copied, except sound
// that is converted.
func (a Audio) args() []string {
	track := "0:a:0"
	if a.Index > 0 {
		track = "0:" + strconv.Itoa(a.Index)
	}
	out := []string{"-map", "0:v:0", "-map", track, "-c:v", "copy"}
	if !a.Convert {
		return append(out, "-c:a", "copy")
	}
	ch, rate := min(max(a.Channels, 1), MaxChannels), "192k"
	if ch > 2 {
		rate = "384k"
	}
	return append(out, "-c:a", "aac", "-b:a", rate, "-ac", strconv.Itoa(ch), "-ar", "48000")
}

// seek is the option for starting at a time. Converted sound would start
// exactly there, while copied video starts at the keyframe before it; both
// must start together.
func (a Audio) seek(at float64) []string {
	out := []string{"-ss", strconv.FormatFloat(at, 'f', 3, 64)}
	if a.Convert {
		out = append(out, "-noaccurate_seek")
	}
	return out
}
