package stream

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// SegmentSeconds matches the segment duration PMS advertises in its MPD.
const SegmentSeconds = 5

type Manager struct {
	dir string

	mu       sync.Mutex
	sessions map[string]*session
	rewinds  sync.Mutex // one at a time, so video and audio share theirs
}

type session struct {
	file     string
	out      Output
	dir      string
	startNum int // PMS segment number of ffmpeg's first segment
	run      *run

	mu       sync.Mutex
	low      int // first of ffmpeg's segments (from 1) still on disk
	wanted   int // the one asked for last
	lastUsed time.Time
}

// rewindLead is how many segments before the one asked for a rewind starts:
// video and audio are asked for separately and one may be a little behind.
const rewindLead = 4

func NewManager(dir string) (*Manager, error) {
	if err := prepare(dir, "dash-"); err != nil {
		return nil, err
	}
	m := &Manager{dir: dir, sessions: map[string]*session{}}
	go m.reapIdle()
	return m, nil
}

// SetDir moves where new sessions write; running sessions keep theirs.
func (m *Manager) SetDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	m.mu.Lock()
	m.dir = dir
	m.mu.Unlock()
	return nil
}

// Start (re)starts session id at offset seconds. PMS restarts the same
// session on every seek, numbering segments from offset/SegmentSeconds.
func (m *Manager) Start(id, file string, out Output, offset float64) error {
	if out.Video.Converts() {
		out.Video.KeyEvery = SegmentSeconds
	}
	m.Stop(id)

	m.mu.Lock()
	parent := m.dir
	m.mu.Unlock()
	dir, err := os.MkdirTemp(parent, "dash-")
	if err != nil {
		return err
	}
	startNum := int(offset) / SegmentSeconds
	args := append([]string{"-hide_banner", "-loglevel", "error"}, out.before()...)
	if offset > 0 {
		args = append(append(args, out.seek(offset)...), "-copyts")
	}
	args = append(args, input(file)...)
	args = append(args, out.args()...)
	args = append(args,
		"-f", "dash", "-seg_duration", strconv.Itoa(SegmentSeconds),
		"-use_template", "1", "-use_timeline", "0",
		"-init_seg_name", "init-$RepresentationID$.m4s",
		"-media_seg_name", "chunk-$RepresentationID$-$Number$.m4s",
		filepath.Join(dir, "ffmpeg.mpd"))

	s := &session{file: file, out: out, dir: dir, startNum: startNum, low: 1, wanted: 1, lastUsed: time.Now()}
	if s.run, err = start(args, s.lead); err != nil {
		_ = os.RemoveAll(dir)
		return err
	}

	m.mu.Lock()
	other := m.sessions[id] // started meanwhile by a repeated request
	m.sessions[id] = s
	m.mu.Unlock()
	other.stop()
	slog.Info("dash session started", "session", id, "offset", offset, "file", logName(file),
		"video", out.Video.describe(), "sound_converted", out.Audio.Convert)
	slog.Debug("ffmpeg command", "file", logName(file), "cmd", commandLine(args, file))
	return nil
}

func (m *Manager) Stop(id string) {
	m.mu.Lock()
	s := m.sessions[id]
	delete(m.sessions, id)
	m.mu.Unlock()
	s.stop()
}

// Close stops every session (at shutdown).
func (m *Manager) Close() {
	m.mu.Lock()
	all := m.sessions
	m.sessions = map[string]*session{}
	m.mu.Unlock()
	for _, s := range all {
		s.stop()
	}
}

func (s *session) stop() {
	if s == nil {
		return
	}
	s.run.stop()
	_ = os.RemoveAll(s.dir)
}

func (m *Manager) get(id string) (*session, error) {
	m.mu.Lock()
	s := m.sessions[id]
	m.mu.Unlock()
	if s == nil {
		return nil, ErrNoSession
	}
	s.mu.Lock()
	s.lastUsed = time.Now()
	s.mu.Unlock()
	return s, nil
}

// Header returns the init segment for a representation (0 video, 1 audio).
func (m *Manager) Header(ctx context.Context, id string, rep int) (string, error) {
	s, err := m.get(id)
	if err != nil {
		return "", err
	}
	// The init segment is final once the first media segment is.
	s.mu.Lock()
	first := s.low == 1
	s.mu.Unlock()
	if first {
		if err := waitSegment(ctx, s.path(rep, 1), s.path(rep, 2), s.run.done); err != nil {
			// The graphics card could not decode it: again on the processor.
			if s.out.Video.HWDecode && s.run.failed() {
				slog.Warn("graphics card could not decode this file, decoding on the processor", "file", logName(s.file), "err", s.run.err)
				out := s.out
				out.Video.HWDecode = false
				if err := m.Start(id, s.file, out, float64((s.startNum)*SegmentSeconds)); err != nil {
					return "", err
				}
				return m.Header(ctx, id, rep)
			}
			return "", err
		}
	}
	return filepath.Join(s.dir, fmt.Sprintf("init-%d.m4s", rep)), nil
}

// Segment returns PMS segment n of a representation. One from before what is
// on disk (a rewind) starts ffmpeg again there.
func (m *Manager) Segment(ctx context.Context, id string, rep, n int) (string, error) {
	s, err := m.get(id)
	if err != nil {
		return "", err
	}
	if !s.want(n) {
		if s, err = m.rewind(id, n); err != nil {
			return "", err
		}
	}
	k := n - s.startNum + 1
	waited := time.Now()
	if err := waitSegment(ctx, s.path(rep, k), s.path(rep, k+1), s.run.done); err != nil {
		return "", err
	}
	if w := time.Since(waited); rep == 0 && k > 3 && s.out.Video.Converts() && w > SegmentSeconds*time.Second {
		slog.Warn("conversion is slower than real time", "file", logName(s.file), "segment", n,
			"waited", w.Round(100*time.Millisecond), "segment_length", SegmentSeconds*time.Second, "video", s.out.Video.describe())
	}
	return s.path(rep, k), nil
}

func (m *Manager) rewind(id string, n int) (*session, error) {
	m.rewinds.Lock()
	defer m.rewinds.Unlock()
	s, err := m.get(id)
	if err != nil || s.want(n) { // the other representation's request did it
		return s, err
	}
	if n < 0 {
		return nil, fmt.Errorf("segment %d does not exist", n)
	}
	if err := m.Start(id, s.file, s.out, float64(max(0, n-rewindLead)*SegmentSeconds)); err != nil {
		return nil, err
	}
	if s, err = m.get(id); err == nil {
		s.want(n)
	}
	return s, err
}

// want records that segment n was asked for and deletes what lies far behind
// it. It reports false for a segment this run does not have (any more).
func (s *session) want(n int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := n - s.startNum + 1
	if k < s.low {
		return false
	}
	s.wanted = k
	for ; s.low < k-behindSegments; s.low++ {
		for rep := range 2 {
			_ = os.Remove(s.path(rep, s.low))
		}
	}
	return true
}

func (s *session) path(rep, k int) string {
	return filepath.Join(s.dir, fmt.Sprintf("chunk-%d-%d.m4s", rep, k))
}

// lead is how many finished segments lie past the one asked for last.
func (s *session) lead() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.low
	for exists(s.path(0, k+1)) && exists(s.path(1, k+1)) {
		k++
	}
	return k - 1 - s.wanted
}

// Touch keeps a session alive while its viewer has paused.
func (m *Manager) Touch(id string) { _, _ = m.get(id) }

func (m *Manager) reapIdle() {
	for range time.Tick(30 * time.Second) {
		var idle []string
		m.mu.Lock()
		for id, s := range m.sessions {
			s.mu.Lock()
			if time.Since(s.lastUsed) > idleTimeout {
				idle = append(idle, id)
			}
			s.mu.Unlock()
		}
		m.mu.Unlock()
		for _, id := range idle {
			slog.Info("dash session idle, stopping", "session", id)
			m.Stop(id)
		}
	}
}
