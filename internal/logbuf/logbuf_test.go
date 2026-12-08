package logbuf

import (
	"log/slog"
	"strings"
	"testing"
)

func TestRingKeepsParsesAndRedacts(t *testing.T) {
	r := New(3)
	log := slog.New(slog.NewTextHandler(r, &slog.HandlerOptions{Level: slog.LevelDebug}))
	log.Debug("request", "path", "/x", "query", "X-Plex-Token=SECRET&a=1")
	log.Info("resolved", "movie", "Dune")
	log.Warn("scraper failed", "scraper", "Comet_1")
	log.Error("boom")
	all, last := r.Query(0, "debug", "", 0)
	if len(all) != 3 || last != 4 {
		t.Fatalf("kept %d (last %d), want the newest 3 of 4", len(all), last)
	}
	if all[0].Msg != "resolved" || !strings.Contains(all[0].Text, "movie=Dune") {
		t.Fatalf("parsed %+v", all[0])
	}
	warn, _ := r.Query(0, "warn", "", 0)
	if len(warn) != 2 {
		t.Fatalf("warn and up: %d", len(warn))
	}
	if got, _ := r.Query(2, "debug", "comet", 0); len(got) != 1 || got[0].Level != "WARN" {
		t.Fatalf("search after seq 2: %+v", got)
	}
	r2 := New(10)
	slog.New(slog.NewTextHandler(r2, nil)).Info("request", "query", "X-Plex-Token=SECRET&apikey=KEY2")
	l, _ := r2.Query(0, "", "", 0)
	if strings.Contains(l[0].Text, "SECRET") || strings.Contains(l[0].Text, "KEY2") {
		t.Fatalf("token shown: %s", l[0].Text)
	}
}

func TestRedactStderr(t *testing.T) {
	var b strings.Builder
	slog.New(slog.NewTextHandler(Redact(&b), nil)).Warn("x", "err", `Get "https://api.themoviedb.org/3/tv/1?api_key=SECRET&a=1": canceled`)
	if strings.Contains(b.String(), "SECRET") {
		t.Fatalf("key in the log: %s", b.String())
	}
}
