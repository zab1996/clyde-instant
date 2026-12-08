package stream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// HLS serves a VOD playlist whose segments start exactly on video keyframes,
// so a stream copy (no re-encode) can be cut where the playlist says.
//
// Two ffmpeg behaviours shape this (measured on MKV, see docs/decisions.md):
//   - input -ss X lands on the last keyframe at or before roughly X-0.1s, so
//     to start on keyframe k ffmpeg is asked for a point inside k's gap;
//   - the segment muxer's -segment_times are relative to the first output
//     packet, which with -copyts is keyframe k (audio may lead it by a few ms,
//     which only moves a split point earlier than its keyframe).

// minSegmentSeconds groups short keyframe intervals into one segment.
const minSegmentSeconds = 4.0

// restartAhead is how far past ffmpeg's progress a request may be before the
// encoder is restarted at the requested segment (a seek) instead of waited for.
const restartAhead = 3

type Segment struct {
	Start, Duration float64
}

// Segments splits [0, duration) at keyframes into segments of at least
// minSegmentSeconds (the last one may be shorter).
func Segments(keyframes []float64, duration float64) []Segment {
	var segs []Segment
	start := 0.0
	for _, k := range keyframes {
		if k-start >= minSegmentSeconds && k < duration {
			segs = append(segs, Segment{start, k - start})
			start = k
		}
	}
	if duration > start {
		segs = append(segs, Segment{start, duration - start})
	}
	return segs
}

// fixedSegmentSeconds is the segment length planned for remote files.
const fixedSegmentSeconds = 6.0

// tokenRe finds credentials in links (debrid tokens, API keys).
var tokenRe = regexp.MustCompile(`(?i)((?:token|apikey|api_key|key)=)[^&\s'"]+`)

// redactingStderr passes ffmpeg's messages to stderr with tokens hidden:
// they quote the input link, which can carry a debrid token.
type redactingStderr struct{}

func (redactingStderr) Write(p []byte) (int, error) {
	os.Stderr.Write(tokenRe.ReplaceAll(p, []byte("${1}…")))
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

func remote(file string) bool {
	return strings.HasPrefix(file, "http://") || strings.HasPrefix(file, "https://")
}

// FixedSegments splits [0, duration) into equal segments of about size
// seconds (the last one shorter).
func FixedSegments(duration, size float64) []Segment {
	var segs []Segment
	for start := 0.0; start < duration; start += size {
		segs = append(segs, Segment{start, math.Min(size, duration-start)})
	}
	return segs
}

// Keyframes lists the presentation times of the first video stream's
// keyframes. It reads packet flags only, without decoding.
func Keyframes(ctx context.Context, file string) ([]float64, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-select_streams", "v:0",
		"-show_entries", "packet=pts_time,flags", "-of", "csv=p=0", file).Output()
	if err != nil {
		return nil, err
	}
	var kf []float64
	for _, line := range strings.Split(string(out), "\n") {
		pts, flags, ok := strings.Cut(strings.TrimSpace(line), ",")
		if !ok || !strings.Contains(flags, "K") {
			continue
		}
		if t, err := strconv.ParseFloat(pts, 64); err == nil {
			kf = append(kf, t)
		}
	}
	if len(kf) == 0 {
		return nil, errors.New("no video keyframes found")
	}
	return kf, nil
}

type HLS struct {
	dir string

	mu       sync.Mutex
	plans    map[string][]Segment // file -> segments
	sessions map[string]*hlsSession
}

type hlsSession struct {
	file string
	segs []Segment
	dir  string

	mu       sync.Mutex
	from     int // first segment the running ffmpeg produces
	cancel   context.CancelFunc
	done     chan struct{}
	lastUsed time.Time
}

func NewHLS(dir string) (*HLS, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	h := &HLS{dir: dir, plans: map[string][]Segment{}, sessions: map[string]*hlsSession{}}
	go h.reapIdle()
	return h, nil
}

// Plan returns (and caches) the segment layout for a file.
func (h *HLS) Plan(ctx context.Context, file string, duration float64) ([]Segment, error) {
	h.mu.Lock()
	segs, ok := h.plans[file]
	h.mu.Unlock()
	if ok {
		return segs, nil
	}
	if remote(file) {
		// A debrid link or Usenet stream: listing every keyframe means
		// reading the whole file over the network, far longer than a
		// player waits. Fixed segments need nothing read; ffmpeg cuts each
		// at the next keyframe and the copied timestamps keep players in
		// time.
		segs = FixedSegments(duration, fixedSegmentSeconds)
	} else {
		kf, err := Keyframes(ctx, file)
		if err != nil {
			return nil, err
		}
		segs = Segments(kf, duration)
	}
	if len(segs) == 0 {
		return nil, errors.New("hls: unknown duration")
	}
	h.mu.Lock()
	h.plans[file] = segs
	h.mu.Unlock()
	return segs, nil
}

// Playlist writes the VOD media playlist for a file.
func Playlist(segs []Segment) string {
	target := 1.0
	for _, s := range segs {
		target = math.Max(target, s.Duration)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:0\n", int(math.Ceil(target)))
	for i, s := range segs {
		fmt.Fprintf(&b, "#EXTINF:%.6f,\n%d.ts\n", s.Duration, i)
	}
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String()
}

// SetDir moves where new sessions write; running sessions keep theirs.
func (h *HLS) SetDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	h.mu.Lock()
	h.dir = dir
	h.mu.Unlock()
	return nil
}

// Open registers a session for file. Segments are produced on demand.
func (h *HLS) Open(ctx context.Context, id, file string, duration float64) error {
	segs, err := h.Plan(ctx, file, duration)
	if err != nil {
		return err
	}
	h.Close(id)
	h.mu.Lock()
	dir := filepath.Join(h.dir, "hls-"+sanitize(id))
	h.mu.Unlock()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	h.mu.Lock()
	h.sessions[id] = &hlsSession{file: file, segs: segs, dir: dir, from: -1, lastUsed: time.Now()}
	h.mu.Unlock()
	return nil
}

func (h *HLS) Close(id string) {
	h.mu.Lock()
	s := h.sessions[id]
	delete(h.sessions, id)
	h.mu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	s.stopLocked()
	s.mu.Unlock()
	os.RemoveAll(s.dir)
}

// SessionSegments returns the plan of an open session.
func (h *HLS) SessionSegments(id string) ([]Segment, error) {
	h.mu.Lock()
	s := h.sessions[id]
	h.mu.Unlock()
	if s == nil {
		return nil, ErrNoSession
	}
	return s.segs, nil
}

// Segment returns the path of segment n, starting or restarting ffmpeg when
// n is not what the running one is about to write.
func (h *HLS) Segment(ctx context.Context, id string, n int) (string, error) {
	h.mu.Lock()
	s := h.sessions[id]
	h.mu.Unlock()
	if s == nil {
		return "", ErrNoSession
	}
	if n < 0 || n >= len(s.segs) {
		return "", fmt.Errorf("segment %d out of range", n)
	}
	path := filepath.Join(s.dir, fmt.Sprintf("%d.ts", n))
	next := filepath.Join(s.dir, fmt.Sprintf("%d.ts", n+1))

	s.mu.Lock()
	s.lastUsed = time.Now()
	if !(exists(next) || (n == len(s.segs)-1 && exists(path) && s.finishedLocked())) {
		if s.from < 0 || n < s.from || n > s.producedLocked()+restartAhead {
			if err := s.startLocked(n); err != nil {
				s.mu.Unlock()
				return "", err
			}
		}
	}
	done := s.done
	s.mu.Unlock()

	if err := waitSegment(ctx, path, next, done); err != nil {
		return "", err
	}
	return path, nil
}

func (s *hlsSession) finishedLocked() bool {
	if s.done == nil {
		return false
	}
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// producedLocked is the highest segment index on disk from the current run.
func (s *hlsSession) producedLocked() int {
	i := s.from
	for exists(filepath.Join(s.dir, fmt.Sprintf("%d.ts", i+1))) {
		i++
	}
	return i
}

func (s *hlsSession) stopLocked() {
	if s.cancel != nil {
		s.cancel()
		<-s.done
		s.cancel = nil
	}
}

func (s *hlsSession) startLocked(n int) error {
	s.stopLocked()
	seg := s.segs[n]
	// Aim inside the first keyframe interval so ffmpeg lands on seg.Start.
	seek := seg.Start + math.Min(seg.Duration/2, 1.0)
	if n == 0 {
		seek = 0
	}
	var splits []string
	for _, later := range s.segs[n+1:] {
		splits = append(splits, strconv.FormatFloat(later.Start-seg.Start, 'f', 3, 64))
	}
	args := []string{"-hide_banner", "-loglevel", "error"}
	if seek > 0 {
		args = append(args, "-ss", strconv.FormatFloat(seek, 'f', 3, 64))
	}
	args = append(args, "-copyts", "-i", s.file, "-map", "0:v:0", "-map", "0:a:0", "-c", "copy",
		"-muxdelay", "0", "-muxpreload", "0", "-f", "segment", "-segment_format", "mpegts",
		"-segment_start_number", strconv.Itoa(n), "-reset_timestamps", "0")
	if len(splits) > 0 {
		args = append(args, "-segment_times", strings.Join(splits, ","))
	} else {
		args = append(args, "-segment_time", "100000")
	}
	args = append(args, filepath.Join(s.dir, "%d.ts"))

	// Files from an earlier run past n may not line up with this one.
	for i := n; i < len(s.segs); i++ {
		os.Remove(filepath.Join(s.dir, fmt.Sprintf("%d.ts", i)))
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.Stderr = redactingStderr{}
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	done := make(chan struct{})
	go func() {
		if err := cmd.Wait(); err != nil && ctx.Err() == nil {
			slog.Warn("ffmpeg (hls) exited", "file", logName(s.file), "err", err)
		}
		close(done)
	}()
	s.from, s.cancel, s.done = n, cancel, done
	slog.Info("hls segmenter started", "file", logName(s.file), "segment", n, "at", seg.Start)
	return nil
}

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

func (h *HLS) reapIdle() {
	for range time.Tick(30 * time.Second) {
		var idle []string
		h.mu.Lock()
		for id, s := range h.sessions {
			s.mu.Lock()
			if time.Since(s.lastUsed) > idleTimeout {
				idle = append(idle, id)
			}
			s.mu.Unlock()
		}
		h.mu.Unlock()
		for _, id := range idle {
			slog.Info("hls session idle, stopping", "session", id)
			h.Close(id)
		}
	}
}
