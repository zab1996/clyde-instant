package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	seeded := 0
	s, err := Open(path, func() Config { seeded++; c := Defaults(dir); c.Keys["tmdb"] = "k"; return c })
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("config file: %v %v", st, err)
	}

	var seen []string
	s.OnChange(func(old, cur Config) { seen = append(seen, old.Server.Name+"->"+cur.Server.Name) })
	if err := s.Update(func(c *Config) error { c.Server.Name = "Den"; return nil }); err != nil {
		t.Fatal(err)
	}
	// Invalid and failed changes leave everything as it was.
	if err := s.Update(func(c *Config) error { c.Server.Name = "X"; c.Server.Listen = "nope"; return nil }); err == nil {
		t.Error("invalid listen accepted")
	}
	if err := s.Update(func(c *Config) error { c.Server.Name = "Y"; return errors.New("no") }); err == nil {
		t.Error("failed update applied")
	}
	if got := s.Get().Server.Name; got != "Den" {
		t.Errorf("name = %q", got)
	}
	if len(seen) != 1 || seen[0] != "Clyde Instant->Den" {
		t.Errorf("subscribers saw %v", seen)
	}

	// Copies are independent of the store.
	c := s.Get()
	c.Keys["tmdb"] = "changed"
	if s.Get().Keys["tmdb"] != "k" {
		t.Error("Get returned the store's own map")
	}

	again, err := Open(path, func() Config { seeded++; return Defaults(dir) })
	if err != nil {
		t.Fatal(err)
	}
	if seeded != 1 || again.Get().Server.Name != "Den" || again.Get().Keys["tmdb"] != "k" {
		t.Errorf("reload: seeded %d, %+v", seeded, again.Get())
	}
}

func TestFoldersAreAbsolute(t *testing.T) {
	c := Defaults("data")
	if !filepath.IsAbs(c.Storage.CacheDir) || !filepath.IsAbs(c.Storage.SegmentsDir) {
		t.Errorf("defaults: %+v", c.Storage)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	os.WriteFile(path, []byte(`{"server":{"name":"P","listen":":1"},"storage":{"cache_dir":"data/cache","segments_dir":"/x"}}`), 0o600)
	s, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Get().Storage.CacheDir; !filepath.IsAbs(got) {
		t.Errorf("relative folder kept: %s", got)
	}
}

func TestTimeZone(t *testing.T) {
	c := Defaults(t.TempDir())
	c.Server.TimeZone = "America/Toronto"
	if err := c.Validate(); err != nil || c.Zone().String() != "America/Toronto" {
		t.Errorf("%v %v", err, c.Zone())
	}
	c.Server.TimeZone = "Mars/Olympus"
	if c.Validate() == nil {
		t.Error("an unknown zone was accepted")
	}
	c.Server.TimeZone = ""
	if c.Zone() != time.Local {
		t.Error("empty must be this machine's")
	}
}
