package logbuf

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestTeeKeepsDetailOffTheConsole(t *testing.T) {
	var console bytes.Buffer
	ring := New(10)
	log := slog.New(Tee(
		slog.NewTextHandler(&console, &slog.HandlerOptions{Level: slog.LevelInfo}),
		slog.NewTextHandler(ring, &slog.HandlerOptions{Level: slog.LevelDebug}))).With("app", "x")
	log.Debug("detail")
	log.Info("news")
	if strings.Contains(console.String(), "detail") || !strings.Contains(console.String(), "news app=x") {
		t.Errorf("console: %q", console.String())
	}
	lines, _ := ring.Query(0, "debug", "", 0)
	if len(lines) != 2 || lines[0].Msg != "detail" {
		t.Errorf("ring: %+v", lines)
	}
}
