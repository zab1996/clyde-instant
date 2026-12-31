package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/zab1996/clyde-instant/internal/budget"
	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/fsutil"
	"github.com/zab1996/clyde-instant/internal/library"
	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/resolve"
	"github.com/zab1996/clyde-instant/internal/webui"
)

// This file is the web UI's view of the server (webui.App).

var _ webui.App = (*onDemand)(nil)

func (od *onDemand) Status(ctx context.Context) webui.Status {
	st := webui.Status{}
	if od.status != nil {
		st = od.status(ctx)
	}
	st.ActiveVersion, _, _ = od.activeVersion()
	keys := od.Keys()
	c := od.cfg.Get()
	usenet := false
	for _, p := range c.Usenet {
		usenet = usenet || p.Enabled
	}
	st.Providers = []webui.ProviderStatus{{Name: "TorBox", Configured: keys["torbox"]}, {Name: "Real-Debrid", Configured: keys["realdebrid"]},
		{Name: "Usenet", Configured: usenet}}
	st.Resolves = len(od.resolver.Records())
	st.Budget = budget.Default.Stats()
	return st
}

func (od *onDemand) Streams() []webui.StreamStatus {
	if od.streams == nil {
		return nil
	}
	return od.streams()
}

func (od *onDemand) Plays(ctx context.Context) []webui.PlayStatus {
	if od.plays == nil {
		return nil
	}
	return od.plays(ctx)
}

func (od *onDemand) Records() []resolve.Record            { return od.resolver.Records() }
func (od *onDemand) Record(id int) (resolve.Record, bool) { return od.resolver.Record(id) }
func (od *onDemand) Library() *library.Library            { return od.lib }

// Pin pins a release to a title ("" unpins). Titles are picked again when
// next opened, from the searches already made.
func (od *onDemand) Pin(key, release string) error {
	if err := od.resolver.Pins.Set(key, release); err != nil {
		return err
	}
	od.mu.Lock()
	defer od.mu.Unlock()
	od.versionsChangedLocked()
	return nil
}
func (od *onDemand) Resolve(ctx context.Context, m *catalog.Movie) error { return od.resolve(ctx, m) }

func (od *onDemand) Versions() (map[string]rank.Version, string) {
	od.mu.Lock()
	defer od.mu.Unlock()
	return maps.Clone(od.versions), od.settings.ActiveVersion
}

// changeVersions saves a changed copy of the Versions; nothing changes when it
// cannot be written.
func (od *onDemand) changeVersions(change func(vs map[string]rank.Version)) error {
	next := maps.Clone(od.versions)
	change(next)
	if reflect.DeepEqual(next, od.versions) {
		return nil
	}
	if err := fsutil.WriteJSON(od.path("versions.json"), next); err != nil {
		return err
	}
	od.versions = next
	od.versionsChangedLocked()
	return nil
}

func (od *onDemand) SaveVersion(name string, v rank.Version) error {
	if name == "" {
		return errors.New("a Version needs a name")
	}
	od.mu.Lock()
	defer od.mu.Unlock()
	return od.changeVersions(func(vs map[string]rank.Version) { vs[name] = v })
}

// RenameVersion saves v as to in place of from, which Versions falling back
// to it and the active one follow.
func (od *onDemand) RenameVersion(from, to string, v rank.Version) error {
	if to == "" {
		return errors.New("a Version needs a name")
	}
	od.mu.Lock()
	defer od.mu.Unlock()
	if _, taken := od.versions[to]; taken {
		return fmt.Errorf("a Version named %s exists", to)
	}
	err := od.changeVersions(func(vs map[string]rank.Version) {
		delete(vs, from)
		vs[to] = v
		moveFallbacks(vs, from, to)
	})
	if err != nil {
		return err
	}
	if err := od.moveUsers(from, to); err != nil {
		return err
	}
	if od.settings.ActiveVersion != from {
		return nil
	}
	od.settings.ActiveVersion = to
	return od.saveSettingsLocked()
}

func (od *onDemand) DeleteVersion(name string) error {
	od.mu.Lock()
	defer od.mu.Unlock()
	if name == od.settings.ActiveVersion {
		return errors.New("everyone plays with this Version: choose another for everyone first")
	}
	err := od.changeVersions(func(vs map[string]rank.Version) {
		delete(vs, name)
		moveFallbacks(vs, name, "None")
	})
	if err != nil {
		return err
	}
	return od.moveUsers(name, "")
}

// moveUsers gives the viewers who have Version from the Version to; "" means
// everyone's.
func (od *onDemand) moveUsers(from, to string) error {
	c := od.cfg.Get()
	if !slices.Contains(slices.Collect(maps.Values(c.UserVersions)), from) &&
		!slices.Contains(slices.Collect(maps.Values(c.AwayVersions)), from) {
		return nil
	}
	return od.cfg.Update(func(c *config.Config) error {
		for _, m := range []map[string]string{c.UserVersions, c.AwayVersions} {
			for id, name := range m {
				switch {
				case name != from:
				case to == "":
					delete(m, id)
				default:
					m[id] = to
				}
			}
		}
		return nil
	})
}

// moveFallbacks points the Versions that fall back to from at to ("None":
// no fallback, as Clyde writes it).
func moveFallbacks(vs map[string]rank.Version, from, to string) {
	for n, v := range vs {
		if resolve.FallbackOf(v) == from {
			v = maps.Clone(v)
			v["fallback_version"] = to
			vs[n] = v
		}
	}
}

func (od *onDemand) SetActiveVersion(name string) error {
	od.mu.Lock()
	defer od.mu.Unlock()
	if _, ok := od.versions[name]; !ok {
		return fmt.Errorf("no Version %q", name)
	}
	old := od.settings.ActiveVersion
	if name == old {
		return nil
	}
	od.settings.ActiveVersion = name
	if err := od.saveSettingsLocked(); err != nil {
		od.settings.ActiveVersion = old
		return err
	}
	od.versionsChangedLocked()
	return nil
}

func (od *onDemand) key(name string) string { return od.cfg.Get().Keys[name] }

func (od *onDemand) Keys() map[string]bool {
	out := map[string]bool{}
	for k, v := range od.cfg.Get().Keys {
		out[k] = v != ""
	}
	return out
}

func (od *onDemand) SetKey(name, value string) error {
	err := od.cfg.Update(func(c *config.Config) error {
		if value == "" {
			delete(c.Keys, name)
		} else {
			c.Keys[name] = value
		}
		return nil
	})
	if err != nil {
		return err
	}
	switch name {
	case "tmdb":
		od.tmdb.SetKey(value)
	case "torbox", "realdebrid":
		od.resolver.SetProviders(od.providers())
	}
	return nil
}

// providerLabel names a debrid account the way the UI does elsewhere.
func providerLabel(name string) string {
	switch name {
	case "torbox":
		return "TorBox"
	case "realdebrid":
		return "Real-Debrid"
	case "usenet":
		return "Usenet"
	}
	return name
}
