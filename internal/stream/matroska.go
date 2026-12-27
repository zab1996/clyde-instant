package stream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"time"
)

// Plex's desktop apps (Plex for Mac, Windows, Linux, HTPC) take a conversion
// as one Matroska stream over HTTP (protocol=http), not HLS or DASH
// segments: ffmpeg writes streamable Matroska to the response from offset
// on. A seek is a new request with a new offset; nothing is kept between
// requests.

// MatroskaArgs is the ffmpeg command for a stream from offset seconds. With
// copyts the timestamps stay on the title's clock (the app's copyts=1).
func MatroskaArgs(file string, out Output, offset float64, copyts bool) []string {
	out.Video.KeyEvery = 0 // no segments to cut
	if b := out.Video.Burn; b != nil && offset > 0 && !copyts {
		shifted := *b
		shifted.Shift = offset
		out.Video.Burn = &shifted
	}
	args := append([]string{"-hide_banner", "-loglevel", "error"}, out.before()...)
	if offset > 0 {
		args = append(args, "-ss", strconv.FormatFloat(offset, 'f', 3, 64))
	}
	if copyts {
		args = append(args, "-copyts")
	}
	args = append(args, input(file)...)
	args = append(args, out.args()...)
	if out.CopySub > 0 && out.Video.Burn == nil {
		codec := "copy"
		if out.CopySubToSRT {
			codec = "srt"
		}
		args = append(args, "-map", "0:"+strconv.Itoa(out.CopySub), "-c:s", codec)
	}
	return append(args, "-flush_packets", "1", "-f", "matroska", "-live", "1", "pipe:1")
}

// ServeMatroska runs the conversion and copies it to w (flush after each
// write) until it ends or ctx is done. If decoding on the graphics card
// fails before anything was sent, it runs again decoding on the processor.
func ServeMatroska(ctx context.Context, w io.Writer, flush func(), file string, out Output, offset float64, copyts bool) error {
	for {
		args := MatroskaArgs(file, out, offset, copyts)
		slog.Info("matroska stream started", "file", logName(file), "at", offset, "video", out.Video.describe(), "sound_converted", out.Audio.Convert)
		slog.Debug("ffmpeg command", "file", logName(file), "cmd", commandLine(args, file))
		sent, err := runTo(ctx, w, flush, args)
		if err == nil || ctx.Err() != nil {
			return nil
		}
		if sent == 0 && out.Video.HWDecode {
			slog.Warn("graphics card could not decode this file, decoding on the processor", "file", logName(file), "err", err)
			out.Video.HWDecode = false
			continue
		}
		return err
	}
}

// runTo runs ffmpeg with stdout copied to w, and says how much was sent.
func runTo(ctx context.Context, w io.Writer, flush func(), args []string) (int64, error) {
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	dieWithParent(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	started := time.Now()
	var sent int64
	buf := make([]byte, 256<<10)
	var werr error
	for {
		n, rerr := stdout.Read(buf)
		if n > 0 {
			if _, werr = w.Write(buf[:n]); werr != nil {
				break
			}
			sent += int64(n)
			if flush != nil {
				flush()
			}
		}
		if rerr != nil {
			break
		}
	}
	if werr != nil {
		_ = cmd.Process.Kill() // the app went away (a seek starts a new request)
	}
	err = cmd.Wait()
	slog.Debug("matroska stream ended", "sent_mb", sent>>20, "took", time.Since(started).Round(time.Millisecond))
	if werr != nil || ctx.Err() != nil {
		return sent, nil
	}
	if err != nil {
		if msg := bytes.TrimSpace(stderr.Bytes()); len(msg) > 0 {
			return sent, errors.New(string(msg))
		}
		return sent, err
	}
	return sent, nil
}
