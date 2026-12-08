package pms

import (
	"context"
	"fmt"
	"hash/fnv"
	"strconv"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/compat"
)

// One title can play as different files at the same time: each viewer may have
// a Version of their own, and a browser needs other releases than an app. So a
// title that is opened gets a view per Version and kind of client, with its own
// release, media info and subtitles. The library's item stays untouched.

type viewKey struct {
	item    int
	version string
	class   compat.Class
	fit     string // a release swapped in to fit a player (swap.go); "" none
}

type view struct {
	m    *catalog.Movie
	base *catalog.Movie // what it was made from
	used time.Time
}

// maxViews bounds the views kept; ones not used for viewKeep go first.
const (
	maxViews = 2000
	viewKeep = 12 * time.Hour
)

func (s *Server) viewerVersion(ctx context.Context) string {
	if s.VersionFor == nil {
		return ""
	}
	return s.VersionFor(ctx)
}

// tag names a view in the address of its file. A player reads the file without
// always saying what it is, and must get the one it was told about.
func (k viewKey) tag() string {
	h := fnv.New64a()
	fmt.Fprintf(h, "%s|%s", k.version, k.class)
	if k.fit != "" {
		fmt.Fprintf(h, "|%s", k.fit)
	}
	return strconv.FormatUint(h.Sum64()>>12, 10) // fits a JavaScript number
}

// view is the title as the one asking gets it.
func (s *Server) view(ctx context.Context, base *catalog.Movie) *catalog.Movie {
	if base == nil || !base.Remote() {
		return base
	}
	return s.viewFor(viewKey{base.ID, s.viewerVersion(ctx), ClientClass(ctx), ""}, base)
}

func (s *Server) viewFor(k viewKey, base *catalog.Movie) *catalog.Movie {
	s.vmu.Lock()
	defer s.vmu.Unlock()
	now := time.Now()
	old := s.views[k]
	if old != nil && old.base == base {
		old.used = now
		return old.m
	}
	m := base.View()
	switch p := base.Pick(); {
	case old != nil:
		m.TakeStream(old.m) // the library looked the title up again
	case k.fit == "" && (p.Asked == "" || (p.Asked == k.version && k.class == compat.Native)):
		m.TakeStream(base) // the web UI's Test play already found its release
	}
	if s.views == nil {
		s.views = map[viewKey]*view{}
	}
	if len(s.views) >= maxViews {
		oldest := k
		at := now
		for x, v := range s.views {
			if now.Sub(v.used) > viewKeep {
				delete(s.views, x)
			} else if v.used.Before(at) {
				oldest, at = x, v.used
			}
		}
		if len(s.views) >= maxViews {
			delete(s.views, oldest)
		}
	}
	s.views[k] = &view{m, base, now}
	return m
}

// tagged is the view of an item a file address names; nil when there is none
// (any more).
func (s *Server) tagged(item int, tag string) *catalog.Movie {
	s.vmu.Lock()
	defer s.vmu.Unlock()
	for k, v := range s.views {
		if k.item == item && k.tag() == tag {
			v.used = time.Now()
			return v.m
		}
	}
	return nil
}

// tagOf is the tag of a view; the library's own item has its date there, as
// PMS does.
func (s *Server) tagOf(ctx context.Context, m *catalog.Movie) string {
	if !m.Remote() {
		return strconv.FormatInt(m.AddedAt, 10)
	}
	k := viewKey{m.ID, s.viewerVersion(ctx), ClientClass(ctx), ""}
	s.vmu.Lock()
	defer s.vmu.Unlock()
	if v := s.views[k]; v == nil || v.m != m {
		for x, v := range s.views { // a swapped-in release has a view of its own
			if x.item == m.ID && v.m == m {
				return x.tag()
			}
		}
	}
	return k.tag()
}
