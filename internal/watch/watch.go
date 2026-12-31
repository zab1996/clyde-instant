// Package watch keeps what each viewer has watched and where playback
// stopped, from Plex apps' timeline and scrobble calls. It drives resume
// points, watched ticks and Continue Watching. Viewers are plex.tv account
// ids (the owner and Plex Home members each have their own history).
package watch

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/fsutil"
)

// Watched is how far through an item counts as watched, as on PMS.
const Watched = 0.90

// minResume is the least progress worth resuming (opening credits).
const minResume = 60 * time.Second

// saveEvery limits writes while timelines arrive every few seconds.
const saveEvery = 15 * time.Second

type State struct {
	OffsetMs     int64 `json:"offset_ms,omitempty"` // resume point; 0 when none
	DurationMs   int64 `json:"duration_ms,omitempty"`
	ViewCount    int   `json:"view_count,omitempty"`
	LastViewedAt int64 `json:"last_viewed_at,omitempty"` // unix seconds
	// WatchedAt is when it last reached Watched (for "next episode").
	WatchedAt int64 `json:"watched_at,omitempty"`
}

type Store struct {
	path string

	mu      sync.Mutex
	users   map[int64]map[int]State // viewer -> ratingKey -> state
	dirty   bool
	savedAt time.Time
}

type file struct {
	Users map[int64]map[int]State `json:"users"`
}

// Open loads path; a missing file is an empty history. A file from before
// per-viewer history (one flat map) becomes legacyOwner's.
func Open(path string, legacyOwner int64) (*Store, error) {
	s := &Store{path: path, users: map[int64]map[int]State{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(b, &f); err == nil && f.Users != nil {
		s.users = f.Users
		return s, nil
	}
	var flat map[int]State
	if err := json.Unmarshal(b, &flat); err != nil {
		return nil, err
	}
	s.users[legacyOwner] = flat
	s.dirty = true
	return s, nil
}

// items returns a viewer's map, creating it. Callers hold s.mu.
func (s *Store) items(user int64) map[int]State {
	m := s.users[user]
	if m == nil {
		m = map[int]State{}
		s.users[user] = m
	}
	return m
}

func (s *Store) Get(user int64, key int) State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.users[user][key]
}

// finished is where an item counts as watched: at Watched, or at the start of
// its credits when they come first.
func finished(durationMs, creditsMs int64) int64 {
	at := int64(Watched * float64(durationMs))
	if creditsMs > 0 && creditsMs < at {
		return creditsMs
	}
	return at
}

// Progress records a timeline report. creditsMs is where the credits start,
// 0 when not known. Reaching the end (finished) marks the item watched once and clears its resume point; "stopped" saves at once. It
// tells whether this report is the one that counted as a viewing.
func (s *Store) Progress(user int64, key int, offsetMs, durationMs, creditsMs int64, state string) (counted bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.items(user)
	st := items[key]
	now := time.Now().Unix()
	if durationMs > 0 {
		st.DurationMs = durationMs
	}
	st.LastViewedAt = now
	switch {
	case st.DurationMs > 0 && offsetMs >= finished(st.DurationMs, creditsMs):
		// Count a viewing once, not on every report past 90%: only when it
		// was in progress, never counted, or last counted hours ago.
		if st.OffsetMs != 0 || st.WatchedAt == 0 || now-st.WatchedAt > 6*3600 {
			st.ViewCount++
			st.WatchedAt = now
			counted = true
		}
		st.OffsetMs = 0
	case time.Duration(offsetMs)*time.Millisecond >= minResume:
		st.OffsetMs = offsetMs
	}
	items[key] = st
	s.dirty = true
	if state == "stopped" || time.Since(s.savedAt) > saveEvery {
		s.saveLocked()
	}
	return counted
}

// Scrobble marks keys watched; Unscrobble clears them.
func (s *Store) Scrobble(user int64, keys ...int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.items(user)
	now := time.Now().Unix()
	for _, k := range keys {
		st := items[k]
		st.ViewCount = max(st.ViewCount, 1)
		st.OffsetMs, st.WatchedAt, st.LastViewedAt = 0, now, now
		items[k] = st
	}
	s.dirty = true
	s.saveLocked()
}

func (s *Store) Unscrobble(user int64, keys ...int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.items(user)
	for _, k := range keys {
		delete(items, k)
	}
	s.dirty = true
	s.saveLocked()
}

// ClearResume drops an item's resume point ("Remove from Continue
// Watching") without changing whether it was watched.
func (s *Store) ClearResume(user int64, key int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.items(user)
	if st, ok := items[key]; ok {
		st.OffsetMs = 0
		items[key] = st
		s.dirty = true
		s.saveLocked()
	}
}

// Entry is one item with its state, for building rows.
type Entry struct {
	Key int
	State
}

// InProgress lists items with a resume point, most recent first.
func (s *Store) InProgress(user int64) []Entry {
	return s.list(user, func(st State) bool { return st.OffsetMs > 0 }, func(st State) int64 { return st.LastViewedAt })
}

// RecentlyWatched lists items watched to the end, most recent first.
func (s *Store) RecentlyWatched(user int64) []Entry {
	return s.list(user, func(st State) bool { return st.ViewCount > 0 && st.OffsetMs == 0 }, func(st State) int64 { return st.WatchedAt })
}

func (s *Store) list(user int64, keep func(State) bool, at func(State) int64) []Entry {
	s.mu.Lock()
	var out []Entry
	for k, st := range s.users[user] {
		if keep(st) {
			out = append(out, Entry{k, st})
		}
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return at(out[i].State) > at(out[j].State) })
	return out
}

// Flush saves pending changes (at shutdown).
func (s *Store) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saveLocked()
}

func (s *Store) saveLocked() {
	if !s.dirty {
		return
	}
	if err := fsutil.WriteJSON(s.path, file{Users: s.users}); err != nil {
		slog.Warn("watch history not saved", "err", err)
		return
	}
	s.dirty, s.savedAt = false, time.Now()
}
