package webui

import (
	"bufio"
	"context"
	"runtime"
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

func TestCPUModelFrom(t *testing.T) {
	arch := runtime.GOARCH
	for _, c := range []struct{ name, cpuinfo, want string }{
		{"x86", "processor\t: 0\nmodel name\t: Intel(R) N150\n", "Intel(R) N150"},
		{"oracle ampere", "processor\t: 0\nCPU implementer\t: 0x41\nCPU part\t: 0xd0c\n\nprocessor\t: 1\nCPU implementer\t: 0x41\nCPU part\t: 0xd0c\n", "Neoverse-N1 (" + arch + ")"},
		{"raspberry pi", "processor\t: 0\nCPU implementer\t: 0x41\nCPU part\t: 0xd0b\n\nModel\t\t: Raspberry Pi 5 Model B Rev 1.0\n", "Raspberry Pi 5 Model B Rev 1.0"},
		{"unknown arm", "CPU implementer\t: 0x61\nCPU part\t: 0x039\n", arch + " (implementer 0x61, part 0x039)"},
		{"empty", "", arch},
	} {
		if got := cpuModelFrom(bufio.NewScanner(strings.NewReader(c.cpuinfo))); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
