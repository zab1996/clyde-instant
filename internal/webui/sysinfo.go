package webui

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zab1996/clyde-instant/internal/config"
)

var uuidRe = regexp.MustCompile(` ?\(UUID: [^)]*\)`)

// started is when this process began, for the log's uptime.
var started = time.Now()

// systemSummary is the machine and its tools, for a shared log: what decides
// whether playing and converting can keep up.
func systemSummary(ctx context.Context, c config.Config) []string {
	var out []string
	p := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	_, docker := os.Stat("/.dockerenv")
	p("Running for %s · in Docker: %s · Go %s", time.Since(started).Round(time.Second), map[bool]string{true: "yes", false: "no"}[docker == nil], runtime.Version())
	p("Processor: %s · %d threads · load %s", cpuModel(), runtime.NumCPU(), firstFields("/proc/loadavg", 3))
	mem := meminfo()
	p("Memory: %s total, %s available · Clyde Instant uses %s", mem["MemTotal"], mem["MemAvailable"], procRSS())
	for _, d := range []struct{ name, path string }{
		{"data", filepath.Dir(c.Storage.CacheDir)}, {"Usenet cache", c.Storage.CacheDir}, {"conversion segments", c.Storage.SegmentsDir},
	} {
		if d.path != "" && d.path != "." {
			p("Disk (%s, %s): %s", d.name, d.path, diskFree(d.path))
		}
	}
	enc := c.Playback.VideoEncoder
	if enc == "" {
		enc = "cpu"
	}
	p("Convert video with: %s · Direct play only: %s", enc, onOff(c.Playback.DirectPlayOnly))
	out = append(out, toolsSummary(ctx)...)
	var names []string
	for _, k := range sortedKeys(c.UserVersions) {
		names = append(names, k+"="+c.UserVersions[k])
	}
	if len(names) > 0 {
		p("Per-person Versions (Plex user id=Version): %s", strings.Join(names, ", "))
	}
	names = nil
	for _, k := range sortedKeys(c.AwayVersions) {
		names = append(names, k+"="+c.AwayVersions[k])
	}
	if len(names) > 0 {
		p("Away-from-home Versions (* = everyone): %s", strings.Join(names, ", "))
	}
	return out
}

func sortedKeys(m map[string]string) []string {
	var k []string
	for x := range m {
		k = append(k, x)
	}
	sort.Strings(k)
	return k
}

var (
	toolsOnce sync.Once
	tools     []string
)

// toolsSummary is ffmpeg and the graphics devices it can reach (worked out
// once: it runs ffmpeg a few times).
func toolsSummary(ctx context.Context) []string {
	toolsOnce.Do(func() {
		run := func(name string, args ...string) string {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			b, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
			if err != nil && len(b) == 0 {
				return "not available (" + err.Error() + ")"
			}
			return string(b)
		}
		ver := strings.SplitN(run("ffmpeg", "-hide_banner", "-version"), "\n", 2)[0]
		hw := strings.Fields(strings.TrimPrefix(run("ffmpeg", "-hide_banner", "-hwaccels"), "Hardware acceleration methods:"))
		tools = append(tools, "ffmpeg: "+ver, "ffmpeg hardware methods: "+strings.Join(hw, " "))
		var have []string
		encs := run("ffmpeg", "-hide_banner", "-encoders")
		filters := run("ffmpeg", "-hide_banner", "-filters")
		for _, e := range []string{"libx264", "h264_nvenc", "h264_vaapi", "h264_qsv"} {
			if strings.Contains(encs, " "+e+" ") {
				have = append(have, e)
			}
		}
		for _, f := range []string{"scale_vaapi", "tonemap_vaapi", "scale_cuda", "tonemap_opencl", "zscale"} {
			if strings.Contains(filters, " "+f+" ") {
				have = append(have, f)
			}
		}
		tools = append(tools, "ffmpeg encoders and filters: "+strings.Join(have, " "))
		dri, _ := filepath.Glob("/dev/dri/*")
		if len(dri) == 0 {
			tools = append(tools, "Intel/AMD graphics (/dev/dri): none reachable")
		} else {
			line := "Intel/AMD graphics (/dev/dri): " + strings.Join(dri, " ")
			if v := run("vainfo", "--display", "drm", "--device", "/dev/dri/renderD128"); v != "" {
				for _, l := range strings.Split(v, "\n") {
					if strings.Contains(l, "Driver version") || strings.Contains(l, "va_openDriver") || strings.Contains(l, "error") {
						line += " · " + strings.TrimSpace(l)
					}
				}
			}
			tools = append(tools, line)
		}
		if g := strings.TrimSpace(run("nvidia-smi", "-L")); strings.HasPrefix(g, "GPU") {
			g = uuidRe.ReplaceAllString(g, "") // a serial number: not needed
			tools = append(tools, "NVIDIA: "+strings.ReplaceAll(g, "\n", "; "))
		} else {
			tools = append(tools, "NVIDIA: none reachable")
		}
	})
	return tools
}

func cpuModel() string {
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return runtime.GOARCH
	}
	defer f.Close()
	return cpuModelFrom(bufio.NewScanner(f))
}

// armCores names the ARM cores /proc/cpuinfo gives only as numbers, by
// "CPU implementer" and "CPU part": the common ones in servers (Oracle
// Ampere, AWS Graviton) and boards (Raspberry Pi).
var armCores = map[string]string{
	"0x41/0xd03": "Cortex-A53",
	"0x41/0xd08": "Cortex-A72",
	"0x41/0xd0b": "Cortex-A76",
	"0x41/0xd0c": "Neoverse-N1",
	"0x41/0xd40": "Neoverse-V1",
	"0x41/0xd49": "Neoverse-N2",
	"0x41/0xd4f": "Neoverse-V2",
	"0xc0/0xac3": "AmpereOne",
}

// cpuModelFrom reads /proc/cpuinfo: x86 says "model name"; ARM has no such
// line, so a board's "Model" (Raspberry Pi) or the first core's
// implementer and part, else the architecture.
func cpuModelFrom(sc *bufio.Scanner) string {
	var board, impl, part string
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "model name":
			return v
		case "Model":
			board = v
		case "CPU implementer":
			if impl == "" {
				impl = v
			}
		case "CPU part":
			if part == "" {
				part = v
			}
		}
	}
	if board != "" {
		return board
	}
	if impl != "" && part != "" {
		if name, ok := armCores[impl+"/"+part]; ok {
			return name + " (" + runtime.GOARCH + ")"
		}
		return runtime.GOARCH + " (implementer " + impl + ", part " + part + ")"
	}
	return runtime.GOARCH
}

func firstFields(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "?"
	}
	f := strings.Fields(string(b))
	return strings.Join(f[:min(n, len(f))], " ")
}

func meminfo() map[string]string {
	out := map[string]string{"MemTotal": "?", "MemAvailable": "?"}
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return out
	}
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok {
			var kb int64
			if _, err := fmt.Sscan(strings.TrimSpace(v), &kb); err == nil {
				out[k] = fmt.Sprintf("%.1f GB", float64(kb)/(1<<20))
			}
		}
	}
	return out
}

func procRSS() string {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return "?"
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "VmRSS:"); ok {
			var kb int64
			fmt.Sscan(strings.TrimSpace(v), &kb)
			return fmt.Sprintf("%d MB", kb>>10)
		}
	}
	return "?"
}

func diskFree(path string) string {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return "not readable (" + err.Error() + ")"
	}
	free := float64(st.Bavail) * float64(st.Bsize) / (1 << 30)
	total := float64(st.Blocks) * float64(st.Bsize) / (1 << 30)
	return fmt.Sprintf("%.1f GB free of %.1f GB", free, total)
}
