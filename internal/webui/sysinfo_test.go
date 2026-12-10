package webui

import (
	"context"
	"strings"
	"testing"

	"github.com/zab1996/clyde-instant/internal/config"
)

func TestSystemSummaryForSharedLogs(t *testing.T) {
	c := config.Defaults(t.TempDir())
	c.Playback.VideoEncoder = "vaapi"
	c.UserVersions = map[string]string{"123": "4k"}
	got := strings.Join(systemSummary(context.Background(), c), "\n")
	t.Log("\n" + got)
	for _, want := range []string{"Processor:", "Memory:", "Disk (data,", "Convert video with: vaapi", "ffmpeg", "NVIDIA:", "Intel/AMD graphics", "123=4k"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
}
