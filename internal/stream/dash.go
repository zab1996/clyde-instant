// Package stream turns a media file into what Plex clients ask for.
//
// Browsers (Plex Web) cannot play MKV directly, so they request a DASH
// "direct stream": the same audio and video, repackaged into fMP4 segments
// without re-encoding. That is what ffmpeg's dash muxer with -c copy does.
package stream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// SegmentSeconds matches the segment duration PMS advertises in its MPD.
const SegmentSeconds = 5

const (
	waitTimeout = 30 * time.Second
	idleTimeout = 2 * time.Minute
)

var ErrNoSession = errors.New("no such transcode session")

type Manager struct {
	dir string

	mu       sync.Mutex
	sessions map[string]*session
}

type session struct {
	dir      string
	startNum int // PMS segment number of ffmpeg's first segment
	cancel   context.CancelFunc
	done     chan struct{}

	mu       sync.Mutex
	lastUsed time.Time
}

func NewManager(dir string) (*Manager, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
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
func (m *Manager) Start(id, file string, offset float64) error {
	m.Stop(id)

	m.mu.Lock()
	dir := filepath.Join(m.dir, sanitize(id))
	m.mu.Unlock()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	startNum := int(offset) / SegmentSeconds
	args := []string{"-hide_banner", "-loglevel", "error"}
	if offset > 0 {
		args = append(args, "-ss", strconv.FormatFloat(offset, 'f', 3, 64), "-copyts")
	}
	args = append(args, "-i", file,
		"-map", "0:v:0", "-map", "0:a:0", "-c", "copy",
		"-f", "dash", "-seg_duration", strconv.Itoa(SegmentSeconds),
		"-use_template", "1", "-use_timeline", "0",
		"-init_seg_name", "init-$RepresentationID$.m4s",
		"-media_seg_name", "chunk-$RepresentationID$-$Number$.m4s",
		filepath.Join(dir, "ffmpeg.mpd"))

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	cmd.Stderr = redactingStderr{}
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	s := &session{dir: dir, startNum: startNum, cancel: cancel, done: make(chan struct{}), lastUsed: time.Now()}
	go func() {
		if err := cmd.Wait(); err != nil && ctx.Err() == nil {
			slog.Warn("ffmpeg exited", "session", id, "err", err)
		}
		close(s.done)
	}()

	m.mu.Lock()
	m.sessions[id] = s
	m.mu.Unlock()
	slog.Info("dash session started", "session", id, "offset", offset)
	return nil
}

func (m *Manager) Stop(id string) {
	m.mu.Lock()
	s := m.sessions[id]
	delete(m.sessions, id)
	m.mu.Unlock()
	if s == nil {
		return
	}
	s.cancel()
	<-s.done
	os.RemoveAll(s.dir)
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
	// The init segment is final once the first media segment exists.
	first := filepath.Join(s.dir, fmt.Sprintf("chunk-%d-1.m4s", rep))
	if err := s.waitReady(ctx, first, filepath.Join(s.dir, fmt.Sprintf("chunk-%d-2.m4s", rep))); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, fmt.Sprintf("init-%d.m4s", rep)), nil
}

// Segment returns PMS segment n of a representation.
func (m *Manager) Segment(ctx context.Context, id string, rep, n int) (string, error) {
	s, err := m.get(id)
	if err != nil {
		return "", err
	}
	k := n - s.startNum + 1
	if k < 1 {
		return "", fmt.Errorf("segment %d is before session start %d", n, s.startNum)
	}
	path := filepath.Join(s.dir, fmt.Sprintf("chunk-%d-%d.m4s", rep, k))
	next := filepath.Join(s.dir, fmt.Sprintf("chunk-%d-%d.m4s", rep, k+1))
	if err := s.waitReady(ctx, path, next); err != nil {
		return "", err
	}
	return path, nil
}

// waitReady waits until path is complete: ffmpeg has started the following
// segment, or ffmpeg has finished.
func (s *session) waitReady(ctx context.Context, path, next string) error {
	deadline := time.NewTimer(waitTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if exists(next) {
			return nil
		}
		select {
		case <-s.done:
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

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func sanitize(id string) string {
	out := make([]rune, 0, len(id))
	for _, r := range id {
		if r == '-' || r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			out = append(out, r)
		}
	}
	return string(out)
}
