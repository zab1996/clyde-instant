package usenet

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/javi11/nntppool/v5"
)

// statsEvery is how often provider counters are written to the log while
// anything changed.
const statsEvery = 5 * time.Minute

// ProviderLine describes one provider's counters since its client started.
func ProviderLine(ps nntppool.ProviderStats) []any {
	ping := "ok"
	switch {
	case ps.Ping.Err != nil:
		ping = "failed: " + ps.Ping.Err.Error()
	case ps.Ping.RTT > 0:
		ping = ps.Ping.RTT.Round(time.Millisecond).String()
	}
	return []any{"provider", ps.Name,
		"connections", fmt.Sprintf("%d of %d in use", ps.ActiveConnections, ps.MaxConnections), "free_slots", ps.AvailableSlots,
		"downloaded_mb", ps.BytesConsumed >> 20, "speed_mbps", fmt.Sprintf("%.1f", ps.SpeedEWMA*8/1e6),
		"first_byte", ps.TTFB.Round(time.Millisecond), "missing_articles", ps.Missing, "errors", ps.Errors, "ping", ping}
}

// FormatLine writes key/value pairs as "key value · key value".
func FormatLine(kv []any) string {
	var parts []string
	for i := 0; i+1 < len(kv); i += 2 {
		parts = append(parts, fmt.Sprintf("%v %v", kv[i], kv[i+1]))
	}
	return strings.Join(parts, " · ")
}

// Stats is a snapshot of every provider's counters (nil with none).
func (p *Pool) Stats() []nntppool.ProviderStats {
	p.mu.RLock()
	c := p.client
	p.mu.RUnlock()
	if c == nil {
		return nil
	}
	return c.Stats().Providers
}

// logStats writes each provider's counters every statsEvery while they
// change: errors and missing articles per provider show a provider that
// drops connections or lacks a release, which a single failed play cannot.
func (p *Pool) logStats() {
	last := map[string][3]int64{}
	for range time.Tick(statsEvery) {
		for _, ps := range p.Stats() {
			now := [3]int64{ps.BytesConsumed, ps.Errors, ps.Missing}
			if now == last[ps.Name] {
				continue
			}
			prev := last[ps.Name]
			last[ps.Name] = now
			args := append(ProviderLine(ps), "new_errors", now[1]-prev[1], "new_missing", now[2]-prev[2])
			level := slog.LevelInfo
			if now[1]-prev[1] > 20 {
				level = slog.LevelWarn
			}
			slog.Log(context.Background(), level, "usenet provider", args...)
		}
	}
}
