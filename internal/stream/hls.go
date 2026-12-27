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
//   - the segment muxer's -segment_times count from the first output packet
//     (6.1) or from zero (5.1), which with -copyts is not the same after a
//     seek; splitsFromZero finds out which.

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
	out  Output
	segs []Segment
	dir  string

	mu       sync.Mutex
	closed   bool
	run      *run
	low      int // first segment of the current run still on disk
	wanted   int // the segment asked for last
	lastUsed time.Time
}

func NewHLS(dir string) (*HLS, error) {
	if err := prepare(dir, "hls-"); err != nil {
		return nil, err
	}
	h := &HLS{dir: dir, plans: map[string][]Segment{}, sessions: map[string]*hlsSession{}}
	go h.reapIdle()
	return h, nil
}

// Plan returns the segment layout for a file; a local file's is cached.
// Converted video has its keyframes placed, so it is cut on a fixed grid.
func (h *HLS) Plan(ctx context.Context, file string, duration float64, converted bool) ([]Segment, error) {
	if duration <= 0 {
		return nil, errors.New("hls: unknown duration")
	}
	if converted {
		return FixedSegments(duration, fixedSegmentSeconds), nil
	}
	if remote(file) {
		// A debrid link or Usenet stream: listing every keyframe means
		// reading the whole file over the network, far longer than a
		// player waits. Fixed segments need nothing read; ffmpeg cuts each
		// at the next keyframe and the copied timestamps keep players in
		// time.
		return FixedSegments(duration, fixedSegmentSeconds), nil
	}
	h.mu.Lock()
	segs, ok := h.plans[file]
	h.mu.Unlock()
	if ok {
		return segs, nil
	}
	kf, err := Keyframes(ctx, file)
	if err != nil {
		return nil, err
	}
	segs = Segments(kf, duration)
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
func (h *HLS) Open(ctx context.Context, id, file string, out Output, duration float64) error {
	if out.Video.Converts() {
		out.Video.KeyEvery = fixedSegmentSeconds
	}
	segs, err := h.Plan(ctx, file, duration, out.Video.Converts())
	if err != nil {
		return err
	}
	h.mu.Lock()
	parent := h.dir
	h.mu.Unlock()
	dir, err := os.MkdirTemp(parent, "hls-")
	if err != nil {
		return err
	}
	h.mu.Lock()
	old := h.sessions[id]
	h.sessions[id] = &hlsSession{file: file, out: out, segs: segs, dir: dir, lastUsed: time.Now()}
	h.mu.Unlock()
	old.close()
	return nil
}

// Stop ends a session and removes its segments.
func (h *HLS) Stop(id string) {
	h.mu.Lock()
	s := h.sessions[id]
	delete(h.sessions, id)
	h.mu.Unlock()
	s.close()
}

// Close stops every session (at shutdown).
func (h *HLS) Close() {
	h.mu.Lock()
	all := h.sessions
	h.sessions = map[string]*hlsSession{}
	h.mu.Unlock()
	for _, s := range all {
		s.close()
	}
}

func (s *hlsSession) close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.run.stop()
	_ = os.RemoveAll(s.dir)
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
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return "", ErrNoSession
	}
	s.lastUsed = time.Now()
	s.wanted = n
	if s.run == nil || n < s.low || n > s.producedLocked()+restartAhead || (s.run.failed() && !exists(s.path(n))) {
		if err := s.startLocked(n); err != nil {
			s.mu.Unlock()
			return "", err
		}
	}
	for ; s.low < n-behindSegments; s.low++ {
		_ = os.Remove(s.path(s.low))
	}
	done := s.run.done
	s.mu.Unlock()

	waited := time.Now()
	if err := waitSegment(ctx, s.path(n), s.path(n+1), done); err != nil {
		if s.softwareDecode() || s.dropTee() {
			return h.Segment(ctx, id, n)
		}
		return "", err
	}
	if s.dropTee() {
		// The run failed opening the subtitle output, after the segment
		// file was created: it is empty.
		return h.Segment(ctx, id, n)
	}
	s.noteWait(n, time.Since(waited))
	return s.path(n), nil
}

// noteWait logs how long a player waited for segment n. Waiting longer than
// the segment lasts, past the first few, means the conversion is slower
// than real time: the picture will stall.
func (s *hlsSession) noteWait(n int, waited time.Duration) {
	length := time.Duration(s.segs[n].Duration * float64(time.Second))
	slog.Debug("hls segment ready", "file", logName(s.file), "segment", n, "waited", waited.Round(time.Millisecond))
	s.mu.Lock()
	warm := n > s.low+2
	s.mu.Unlock()
	if warm && s.out.Video.Converts() && waited > length {
		slog.Warn("conversion is slower than real time", "file", logName(s.file), "segment", n,
			"waited", waited.Round(100*time.Millisecond), "segment_length", length.Round(100*time.Millisecond),
			"video", s.out.Video.describe())
	}
}

// softwareDecode turns decoding on the graphics card off after a run that
// failed with it (a codec profile or card it cannot decode), so the next
// run decodes on the processor. False if it was already off.
func (s *hlsSession) softwareDecode() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.out.Video.HWDecode || s.run == nil || !s.run.failed() {
		return false
	}
	slog.Warn("graphics card could not decode this file, decoding on the processor", "file", logName(s.file), "err", s.run.err)
	s.out.Video.HWDecode = false
	s.run = nil
	return true
}

// cuesUncoveredWait is how long Cues waits for a run that will make the
// segment asked for.
var cuesUncoveredWait = 5 * time.Second

// Cues are the subtitle cues (SRT) the session's runs wrote out so far
// (Output.TeeSub), once segment n is made or ctx ends; false when the
// session writes none. Runs started at different points overlap: a cue
// can come more than once.
func (h *HLS) Cues(ctx context.Context, id string, n int) (string, bool) {
	h.mu.Lock()
	s := h.sessions[id]
	h.mu.Unlock()
	if s == nil {
		return "", false
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	uncovered := time.Now()
	for {
		s.mu.Lock()
		if s.out.TeeSub == 0 || s.out.Video.Burn != nil { // none, or dropped after a failed run
			s.mu.Unlock()
			return "", false
		}
		ready := s.closed || exists(s.path(n+1)) || n == len(s.segs)-1 && exists(s.path(n)) ||
			s.run != nil && n >= s.low && s.run.finished()
		// A run that will reach n soon: the player asks for the picture
		// alongside. None for a while: the caller gets the subtitle
		// another way.
		covered := s.run != nil && n >= s.low && n <= s.producedLocked()+restartAhead
		s.mu.Unlock()
		if ready {
			break
		}
		if covered {
			uncovered = time.Now()
		} else if time.Since(uncovered) > cuesUncoveredWait {
			return "", false
		}
		select {
		case <-ctx.Done():
			ready = true
		case <-tick.C:
		}
		if ready {
			break
		}
	}
	files, _ := filepath.Glob(filepath.Join(s.dir, "cues-*.srt"))
	var b strings.Builder
	for _, f := range files {
		if data, err := os.ReadFile(f); err == nil {
			b.Write(data)
			b.WriteString("\n\n")
		}
	}
	return b.String(), true
}

// dropTee stops writing the subtitle out after a run that failed with it,
// so the picture goes on without (the subtitle then comes another way).
// False if there was none.
func (s *hlsSession) dropTee() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.out.TeeSub == 0 || s.run == nil || !s.run.failed() {
		return false
	}
	slog.Warn("subtitle could not be written out beside the stream; going on without", "file", logName(s.file), "err", s.run.err)
	s.out.TeeSub = 0
	s.run = nil
	return true
}

// Touch keeps a session alive while its viewer has paused.
func (h *HLS) Touch(id string) {
	h.mu.Lock()
	s := h.sessions[id]
	h.mu.Unlock()
	if s != nil {
		s.mu.Lock()
		s.lastUsed = time.Now()
		s.mu.Unlock()
	}
}

func (s *hlsSession) path(n int) string { return filepath.Join(s.dir, strconv.Itoa(n)+".ts") }

// producedLocked is the highest segment index on disk from the current run
// (the one being written included).
func (s *hlsSession) producedLocked() int {
	i := s.low
	for exists(s.path(i + 1)) {
		i++
	}
	return i
}

// lead is how many finished segments lie past the one asked for last.
func (s *hlsSession) lead() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.producedLocked() - 1 - s.wanted
}

func (s *hlsSession) startLocked(n int) error {
	s.run.stop()
	s.run = nil
	seg := s.segs[n]
	// Aim inside the first keyframe interval so ffmpeg lands on seg.Start.
	// Converted video starts exactly where asked.
	seek := seg.Start + math.Min(seg.Duration/2, 1.0)
	if n == 0 {
		seek = 0
	} else if s.out.Video.Converts() {
		seek = seg.Start
	}
	from := seg.Start
	if splitsFromZero() {
		from = 0
	}
	var splits []string
	for _, later := range s.segs[n+1:] {
		splits = append(splits, strconv.FormatFloat(later.Start-from, 'f', 3, 64))
	}
	args := append([]string{"-hide_banner", "-loglevel", "error"}, s.out.before()...)
	if seek > 0 {
		args = append(args, s.out.seek(seek)...)
	}
	args = append(args, "-copyts")
	args = append(args, input(s.file)...)
	args = append(args, s.out.args()...)
	args = append(args,
		"-muxdelay", "0", "-muxpreload", "0", "-f", "segment", "-segment_format", "mpegts",
		"-segment_start_number", strconv.Itoa(n), "-reset_timestamps", "0")
	// A cut waits for a keyframe at its time or later. Times are rounded and the
	// sound can start a frame before or after the picture, so without some room
	// a cut can miss its own keyframe.
	args = append(args, "-segment_time_delta", "0.1")
	if len(splits) > 0 {
		args = append(args, "-segment_times", strings.Join(splits, ","))
	} else {
		args = append(args, "-segment_time", "100000")
	}
	args = append(args, filepath.Join(s.dir, "%d.ts"))
	if s.out.TeeSub > 0 && s.out.Video.Burn == nil {
		// The picked text subtitle, as the run reads past it: cues on the
		// title's clock (-copyts), written out as they come.
		args = append(args, "-map", "0:"+strconv.Itoa(s.out.TeeSub), "-c:s", "srt", "-flush_packets", "1", "-f", "srt",
			filepath.Join(s.dir, "cues-"+strconv.Itoa(n)+".srt"))
	}

	// Segments of an earlier run may not line up with this one's.
	old, _ := filepath.Glob(filepath.Join(s.dir, "*.ts"))
	for _, f := range old {
		_ = os.Remove(f)
	}
	s.low = n
	r, err := start(args, s.lead)
	if err != nil {
		return err
	}
	s.run = r
	slog.Info("hls segmenter started", "file", logName(s.file), "segment", n, "at", seg.Start,
		"video", s.out.Video.describe(), "sound_converted", s.out.Audio.Convert)
	slog.Debug("ffmpeg command", "file", logName(s.file), "cmd", commandLine(args, s.file))
	return nil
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
			h.Stop(id)
		}
	}
}
