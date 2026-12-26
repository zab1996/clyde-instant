package stream

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strconv"
)

// SubtitleArgs is the ffmpeg command that reads one of a file's own text
// subtitles (stream index) out as SRT.
func SubtitleArgs(file string, index int) []string {
	args := append([]string{"-hide_banner", "-loglevel", "error"}, input(file)...)
	return append(args, "-map", "0:"+strconv.Itoa(index), "-c:s", "srt", "-f", "srt", "pipe:1")
}

// ExtractSubtitle reads one of a file's own text subtitles out as SRT. The
// cues are spread through the whole file, so all of it is read.
func ExtractSubtitle(ctx context.Context, file string, index int) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "ffmpeg", SubtitleArgs(file, index)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	dieWithParent(cmd)
	if err := cmd.Run(); err != nil {
		if msg := bytes.TrimSpace(stderr.Bytes()); len(msg) > 0 {
			return nil, errors.New(string(msg))
		}
		return nil, err
	}
	if stdout.Len() == 0 {
		return nil, errors.New("the subtitle track has no cues")
	}
	return stdout.Bytes(), nil
}
