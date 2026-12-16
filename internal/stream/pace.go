package stream

import (
	"log/slog"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// A copy runs far faster than anyone watches: left alone, ffmpeg puts the
// whole film in the segments folder within minutes. It is paused once it is
// aheadSegments past what the player last asked for, and what lies more than
// behindSegments back is deleted. A film then takes a few minutes of disk.
const (
	aheadSegments  = 20 // about two minutes
	behindSegments = 20
	paceEvery      = 200 * time.Millisecond
)

// run is one ffmpeg process.
type run struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error // how it ended; read only after done is closed
}

// start runs ffmpeg with args. lead tells how many segments are finished past
// the one last asked for.
func start(args []string, lead func() int) (*run, error) {
	r := &run{cmd: exec.Command("ffmpeg", args...), done: make(chan struct{})}
	r.cmd.Stderr = &ffmpegLog{}
	dieWithParent(r.cmd)
	if err := r.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		r.err = r.cmd.Wait()
		close(r.done)
	}()
	go r.pace(lead)
	return r, nil
}

func (r *run) pace(lead func() int) {
	t := time.NewTicker(paceEvery)
	defer t.Stop()
	paused := false
	for {
		select {
		case <-r.done:
			return
		case <-t.C:
		}
		n := lead()
		var sig os.Signal
		switch {
		case !paused && n >= aheadSegments:
			sig = syscall.SIGSTOP
		case paused && n < aheadSegments/2:
			sig = syscall.SIGCONT
		default:
			continue
		}
		if err := r.cmd.Process.Signal(sig); err != nil {
			slog.Debug("ffmpeg not paced", "err", err)
			continue
		}
		paused = !paused
	}
}

// stop kills ffmpeg (paused or not) and waits until it is gone.
func (r *run) stop() {
	if r != nil {
		_ = r.cmd.Process.Kill()
		<-r.done
	}
}

// finished reports whether ffmpeg has ended; failed, whether with an error.
func (r *run) finished() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

func (r *run) failed() bool { return r.finished() && r.err != nil }

// input is ffmpeg's options for reading file. A paused read of a link is cut
// by the other side after a while; ffmpeg then goes on where it was.
func input(file string) []string {
	if remote(file) {
		return []string{"-reconnect", "1", "-reconnect_on_network_error", "1", "-reconnect_delay_max", "5", "-i", file}
	}
	return []string{"-i", file}
}
