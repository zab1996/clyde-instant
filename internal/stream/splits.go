package stream

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// splitsFromZero reports how the installed ffmpeg counts -segment_times: from
// timestamp zero, or from the first packet. It tries: six seconds of a blank
// picture that start at 100 s, to be cut after 3 s. Counting from zero, the cut
// is long due and comes at the next keyframe, a second in.
var splitsFromZero = sync.OnceValue(func() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "clyde-instant-*")
	if err != nil {
		slog.Warn("cannot tell how ffmpeg cuts segments; assuming a recent one", "err", err)
		return false
	}
	defer os.RemoveAll(dir)
	out, err := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "error", "-copyts", "-itsoffset", "100",
		"-f", "lavfi", "-i", "color=size=64x64:rate=5:duration=6", "-map", "0:v", "-c:v", "mpeg2video", "-g", "5", "-bf", "0", "-sc_threshold", "1000000000",
		"-f", "segment", "-segment_format", "mpegts", "-segment_times", "3",
		"-segment_list", "pipe:1", "-segment_list_type", "csv", "-segment_list_flags", "cache", filepath.Join(dir, "%d.ts")).Output()
	first, _, _ := strings.Cut(string(out), "\n") // name,start,end of the first piece; its start is not filled in
	f := strings.Split(strings.TrimSpace(first), ",")
	if err != nil || len(f) != 3 {
		slog.Warn("cannot tell how ffmpeg cuts segments; assuming a recent one", "err", err)
		return false
	}
	end, _ := strconv.ParseFloat(f[2], 64) // 101 or 103
	return end < 102
})
