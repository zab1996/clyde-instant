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
	"regexp"
	"sort"
	"sync"
	"time"
)

// diskKeep is how long an article stays on disk after it was saved.
const diskKeep = 6 * time.Hour

// diskMagic starts every cached article file (format version 1).
var diskMagic = []byte("PLA1")

// diskCache keeps decoded articles on disk, so rewinds and repeat plays
// do not fetch them again. Files are named by a hash of the message-ID;
// each is deleted diskKeep after it was saved, and the oldest-used ones go
// sooner when the folder is over its size. A file's modification time is
// when it was saved, so its age survives a restart.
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
	name  string
	size  int64
	saved time.Time
}

type diskWrite struct {
	id string
	a  *Article
}

func newDiskCache() *diskCache {
	d := &diskCache{order: list.New(), byName: map[string]*list.Element{}, writes: make(chan diskWrite, 64)}
	go d.writer()
	go func() {
		for now := range time.Tick(time.Minute) {
			d.expire(now)
		}
	}()
	return d
}

// Configure sets the folder and size; 0 bytes or an empty folder turns the
// cache off. Files already in the folder are indexed; those of a folder no
// longer used, or of a cache turned off, are deleted.
func (d *diskCache) Configure(dir string, maxBytes int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	old := d.dir
	d.dir, d.max = "", 0
	d.order.Init()
	d.byName = map[string]*list.Element{}
	d.size = 0
	if dir != "" {
		dir = filepath.Join(dir, "articles")
	}
	if old != "" && old != dir {
		clearArticles(old)
	}
	if dir == "" || maxBytes <= 0 {
		if dir != "" {
			clearArticles(dir)
		}
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	type found struct {
		name string
		size int64
		at   time.Time
	}
	var files []found
	_ = filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return nil
		}
		if info, err := e.Info(); err == nil {
			if rel, _ := filepath.Rel(dir, path); articleFile.MatchString(filepath.ToSlash(rel)) {
				files = append(files, found{rel, info.Size(), info.ModTime()})
			}
		}
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].at.After(files[j].at) })
	d.dir, d.max = dir, maxBytes
	for _, f := range files {
		d.byName[f.name] = d.order.PushBack(&diskEntry{f.name, f.size, f.at})
		d.size += f.size
	}
	d.evictLocked()
	slog.Info("usenet disk cache", "dir", dir, "max_gb", maxBytes>>30, "used_mb", d.size>>20, "articles", len(files))
	return nil
}

// articleFile matches the files this cache writes, so clearing a folder the
// owner chose never touches anything else.
var articleFile = regexp.MustCompile(`^[0-9a-f]{2}/[0-9a-f]{38}(\.tmp)?$`)

func clearArticles(dir string) {
	_ = filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return nil
		}
		if rel, err := filepath.Rel(dir, path); err == nil && articleFile.MatchString(filepath.ToSlash(rel)) {
			os.Remove(path)
		}
		return nil
	})
}

// expire deletes the articles saved more than diskKeep before now. The files
// go outside the lock, so playback does not wait; an article saved again
// meanwhile is at worst fetched once more.
func (d *diskCache) expire(now time.Time) {
	d.mu.Lock()
	dir := d.dir
	var gone []string
	for el := d.order.Front(); el != nil; {
		next := el.Next()
		if e := el.Value.(*diskEntry); now.Sub(e.saved) >= diskKeep {
			d.order.Remove(el)
			delete(d.byName, e.name)
			d.size -= e.size
			gone = append(gone, e.name)
		}
		el = next
	}
	d.mu.Unlock()
	for _, name := range gone {
		os.Remove(filepath.Join(dir, name))
	}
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
				d.byName[name] = d.order.PushFront(&diskEntry{name, int64(len(b)), time.Now()})
				d.size += int64(len(b))
				d.evictLocked()
			}
		} else {
			os.Remove(path) // turned off or moved during the write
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
	var n [8]byte
	b.Write(binary.LittleEndian.AppendUint64(n[:0], uint64(a.Begin)))
	b.Write(binary.LittleEndian.AppendUint64(n[:0], uint64(a.FileSize)))
	name := a.Name
	if len(name) > 0xffff {
		name = name[:0xffff]
	}
	b.Write(binary.LittleEndian.AppendUint16(n[:0], uint16(len(name))))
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
