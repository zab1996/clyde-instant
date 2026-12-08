package usenet

import (
	"bytes"
	"container/list"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// diskMagic starts every cached article file (format version 1).
var diskMagic = []byte("PLA1")

// diskCache keeps decoded articles on disk, so rewinds and repeat plays
// do not fetch them again. Files are named by a hash of the message-ID;
// the oldest-used ones go first when the folder is over its size.
type diskCache struct {
	mu     sync.Mutex
	dir    string
	max    int64
	size   int64
	order  *list.List // front = most recent; values are *diskEntry
	byName map[string]*list.Element
	writes chan diskWrite
}

type diskEntry struct {
	name string
	size int64
}

type diskWrite struct {
	id string
	a  *Article
}

func newDiskCache() *diskCache {
	d := &diskCache{order: list.New(), byName: map[string]*list.Element{}, writes: make(chan diskWrite, 64)}
	go d.writer()
	return d
}

// Configure sets the folder and size; 0 bytes or an empty folder turns the
// cache off. Files already in the folder are indexed (oldest first).
func (d *diskCache) Configure(dir string, maxBytes int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dir, d.max = "", 0
	d.order.Init()
	d.byName = map[string]*list.Element{}
	d.size = 0
	if dir == "" || maxBytes <= 0 {
		return nil
	}
	dir = filepath.Join(dir, "articles")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	type found struct {
		name string
		size int64
		at   time.Time
	}
	var files []found
	filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return nil
		}
		if info, err := e.Info(); err == nil {
			rel, _ := filepath.Rel(dir, path)
			files = append(files, found{rel, info.Size(), info.ModTime()})
		}
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].at.After(files[j].at) })
	d.dir, d.max = dir, maxBytes
	for _, f := range files {
		d.byName[f.name] = d.order.PushBack(&diskEntry{f.name, f.size})
		d.size += f.size
	}
	d.evictLocked()
	slog.Info("usenet disk cache", "dir", dir, "max_gb", maxBytes>>30, "used_mb", d.size>>20, "articles", len(files))
	return nil
}

func diskName(id string) string {
	sum := sha1.Sum([]byte(id))
	h := hex.EncodeToString(sum[:])
	return filepath.Join(h[:2], h[2:])
}

// get reads an article from disk, or nil.
func (d *diskCache) get(id string) *Article {
	name := diskName(id)
	d.mu.Lock()
	el, ok := d.byName[name]
	dir := d.dir
	if ok {
		d.order.MoveToFront(el)
	}
	d.mu.Unlock()
	if !ok {
		return nil
	}
	path := filepath.Join(dir, name)
	b, err := os.ReadFile(path)
	if err == nil {
		if a, ok := decodeArticle(b); ok {
			now := time.Now()
			os.Chtimes(path, now, now) // keeps the order across restarts
			return a
		}
	}
	d.drop(name)
	return nil
}

// put queues an article to be written; a full queue skips it (playback
// never waits on the disk).
func (d *diskCache) put(id string, a *Article) {
	d.mu.Lock()
	on := d.dir != ""
	d.mu.Unlock()
	if !on {
		return
	}
	select {
	case d.writes <- diskWrite{id, a}:
	default:
	}
}

func (d *diskCache) writer() {
	for w := range d.writes {
		name := diskName(w.id)
		d.mu.Lock()
		dir := d.dir
		_, have := d.byName[name]
		d.mu.Unlock()
		if dir == "" || have {
			continue
		}
		path := filepath.Join(dir, name)
		b := encodeArticle(w.a)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			continue
		}
		tmp := path + ".tmp"
		if os.WriteFile(tmp, b, 0o644) != nil || os.Rename(tmp, path) != nil {
			os.Remove(tmp)
			continue
		}
		d.mu.Lock()
		if d.dir == dir {
			if _, ok := d.byName[name]; !ok {
				d.byName[name] = d.order.PushFront(&diskEntry{name, int64(len(b))})
				d.size += int64(len(b))
				d.evictLocked()
			}
		}
		d.mu.Unlock()
	}
}

func (d *diskCache) drop(name string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if el, ok := d.byName[name]; ok {
		e := el.Value.(*diskEntry)
		d.order.Remove(el)
		delete(d.byName, name)
		d.size -= e.size
		os.Remove(filepath.Join(d.dir, name))
	}
}

func (d *diskCache) evictLocked() {
	for d.size > d.max && d.order.Len() > 0 {
		el := d.order.Back()
		e := el.Value.(*diskEntry)
		d.order.Remove(el)
		delete(d.byName, e.name)
		d.size -= e.size
		os.Remove(filepath.Join(d.dir, e.name))
	}
}

// Used reports the cache's size on disk and its limit.
func (d *diskCache) Used() (used, max int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.size, d.max
}

// encodeArticle: magic, begin, file size (int64 LE), name length (uint16),
// name, data.
func encodeArticle(a *Article) []byte {
	var b bytes.Buffer
	b.Write(diskMagic)
	binary.Write(&b, binary.LittleEndian, a.Begin)
	binary.Write(&b, binary.LittleEndian, a.FileSize)
	name := a.Name
	if len(name) > 0xffff {
		name = name[:0xffff]
	}
	binary.Write(&b, binary.LittleEndian, uint16(len(name)))
	b.WriteString(name)
	b.Write(a.Data)
	return b.Bytes()
}

func decodeArticle(b []byte) (*Article, bool) {
	if len(b) < 22 || !bytes.Equal(b[:4], diskMagic) {
		return nil, false
	}
	a := &Article{Begin: int64(binary.LittleEndian.Uint64(b[4:])), FileSize: int64(binary.LittleEndian.Uint64(b[12:]))}
	n := int(binary.LittleEndian.Uint16(b[20:]))
	if len(b) < 22+n {
		return nil, false
	}
	a.Name = string(b[22 : 22+n])
	a.Data = b[22+n:]
	return a, true
}
