// Package diskcache keeps small files (pictures) on disk up to a size, the
// least recently used going first, and drops what was not used for a while.
// Use order survives a restart: a file's modification time is when it was
// last used.
package diskcache

import (
	"container/list"
	"crypto/sha1"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/fsutil"
)

// Cache is safe for concurrent use.
type Cache struct {
	dir  string
	max  int64
	idle time.Duration // dropped after this long unused; 0: never

	mu     sync.Mutex
	size   int64
	order  *list.List // front = most recent; values are *entry
	byName map[string]*list.Element
}

type entry struct {
	name string
	size int64
	used time.Time
}

// Open indexes dir (making it) and keeps it under maxBytes, dropping files
// not used for idle (0: kept while there is room).
func Open(dir string, maxBytes int64, idle time.Duration) (*Cache, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	c := &Cache{dir: dir, max: maxBytes, idle: idle, order: list.New(), byName: map[string]*list.Element{}}
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	type found struct {
		name string
		size int64
		at   time.Time
	}
	var all []found
	for _, f := range files {
		info, err := f.Info()
		if err != nil || !info.Mode().IsRegular() || filepath.Ext(f.Name()) == ".tmp" {
			continue
		}
		all = append(all, found{f.Name(), info.Size(), info.ModTime()})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].at.After(all[j].at) })
	for _, f := range all {
		c.byName[f.name] = c.order.PushBack(&entry{f.name, f.size, f.at})
		c.size += f.size
	}
	c.mu.Lock()
	c.evictLocked()
	c.mu.Unlock()
	c.Expire(time.Now())
	return c, nil
}

// Expire drops the files not used for the idle time before now.
func (c *Cache) Expire(now time.Time) {
	if c.idle <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for el := c.order.Back(); el != nil; {
		prev := el.Prev()
		e := el.Value.(*entry)
		if now.Sub(e.used) < c.idle {
			break // the rest were used later
		}
		c.order.Remove(el)
		delete(c.byName, e.name)
		c.size -= e.size
		_ = os.Remove(filepath.Join(c.dir, e.name))
		el = prev
	}
}

// ExpireEvery runs Expire every d until done is closed.
func (c *Cache) ExpireEvery(d time.Duration, done <-chan struct{}) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case now := <-t.C:
			c.Expire(now)
		}
	}
}

func name(key string) string {
	sum := sha1.Sum([]byte(key))
	return hex.EncodeToString(sum[:])
}

// Get reads the file kept for key.
func (c *Cache) Get(key string) ([]byte, bool) {
	n := name(key)
	c.mu.Lock()
	el, ok := c.byName[n]
	now := time.Now()
	if ok {
		c.order.MoveToFront(el)
		el.Value.(*entry).used = now
	}
	c.mu.Unlock()
	if !ok {
		return nil, false
	}
	path := filepath.Join(c.dir, n)
	b, err := os.ReadFile(path)
	if err != nil {
		c.drop(n)
		return nil, false
	}
	_ = os.Chtimes(path, now, now) // remembers the use across a restart
	return b, true
}

// Put keeps data for key; a file larger than the whole cache is not kept.
func (c *Cache) Put(key string, data []byte) {
	size := int64(len(data))
	if size > c.max {
		return
	}
	n := name(key)
	if err := fsutil.WriteFile(filepath.Join(c.dir, n), data, 0o644); err != nil {
		slog.Debug("not cached on disk", "err", err)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.byName[n]; ok {
		e := el.Value.(*entry)
		c.size += size - e.size
		e.size, e.used = size, time.Now()
		c.order.MoveToFront(el)
	} else {
		c.byName[n] = c.order.PushFront(&entry{n, size, time.Now()})
		c.size += size
	}
	c.evictLocked()
}

func (c *Cache) drop(n string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.byName[n]; ok {
		c.size -= el.Value.(*entry).size
		c.order.Remove(el)
		delete(c.byName, n)
	}
}

func (c *Cache) evictLocked() {
	for c.size > c.max && c.order.Len() > 0 {
		el := c.order.Back()
		e := el.Value.(*entry)
		c.order.Remove(el)
		delete(c.byName, e.name)
		c.size -= e.size
		_ = os.Remove(filepath.Join(c.dir, e.name))
	}
}

// Used is the size on disk.
func (c *Cache) Used() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.size
}
