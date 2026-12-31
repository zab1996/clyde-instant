package main

import (
	"testing"

	"github.com/zab1996/clyde-instant/internal/budget"
)

func TestNZBgeekIsAskedMoreSlowly(t *testing.T) {
	slow := budget.Rule{PerSecond: 1.0 / 3, Burst: 3, Daily: 50, DownloadsFirst: true}
	usual := budget.Rule{PerSecond: 1, Burst: 10, Daily: 50}
	for host, want := range map[string]budget.Rule{
		"api.nzbgeek.info":  slow,
		"NZBgeek.info":      slow,
		"notnzbgeek.info":   usual,
		"api.althub.co.za":  usual,
		"nzbgeek.info.evil": usual,
	} {
		if got := indexerRule(host, 50); got != want {
			t.Errorf("%s: got %+v, want %+v", host, got, want)
		}
	}
}
