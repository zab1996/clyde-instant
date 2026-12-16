package usenet

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/config"
)

// fakeSource serves a file cut into articles of the given sizes.
type fakeSource struct {
	name    string
	data    []byte
	arts    map[string]*Article
	missing map[string]bool
}

func newFake(name string, data []byte, sizes []int) (*fakeSource, []Segment) {
	f := &fakeSource{name: name, data: data, arts: map[string]*Article{}, missing: map[string]bool{}}
	var segs []Segment
	off := 0
	for i, n := range sizes {
		id := fmt.Sprintf("%s-%d@test", name, i)
		f.arts[id] = &Article{Data: data[off : off+n], FileSize: int64(len(data)), Begin: int64(off), Name: name}
		segs = append(segs, Segment{Number: i + 1, Bytes: int64(n), ID: id})
		off += n
	}
	return f, segs
}

func (f *fakeSource) Fetch(_ context.Context, id string, _ bool) (*Article, error) {
	if f.missing[id] {
		return nil, ErrMissing
	}
	a, ok := f.arts[id]
	if !ok {
		return nil, fmt.Errorf("unknown %s", id)
	}
	return a, nil
}

func randomData(n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(1)).Read(b)
	return b
}

func TestSegFileReads(t *testing.T) {
	data := randomData(10*1000 + 337)
	for name, sizes := range map[string][]int{
		"uniform": {1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000, 1000, 337},
		// A poster that changed article size half-way.
		"uneven": {1000, 1000, 1000, 1500, 1500, 1500, 500, 800, 1000, 537},
	} {
		src, segs := newFake("movie.mkv", data, sizes)
		sf, err := OpenSegFile(context.Background(), src, "movie.mkv", segs)
		if err != nil {
			t.Fatal(err)
		}
		if sf.Size() != int64(len(data)) {
			t.Fatalf("%s: size %d", name, sf.Size())
		}
		for _, tc := range []struct{ off, n int }{{0, 10}, {990, 30}, {2999, 2}, {4321, 3000}, {len(data) - 5, 5}, {0, len(data)}} {
			buf := make([]byte, tc.n)
			n, err := sf.ReadAt(buf, int64(tc.off))
			if err != nil || n != tc.n || !bytes.Equal(buf, data[tc.off:tc.off+tc.n]) {
				t.Errorf("%s: ReadAt(%d, %d) = %d, %v", name, tc.off, tc.n, n, err)
			}
		}
		if n, err := sf.ReadAt(make([]byte, 10), int64(len(data)-3)); n != 3 || err != io.EOF {
			t.Errorf("%s: read past end = %d, %v", name, n, err)
		}
	}
}

func TestSegFileMissingArticle(t *testing.T) {
	data := randomData(5000)
	src, segs := newFake("movie.mkv", data, []int{1000, 1000, 1000, 1000, 1000})
	src.missing[segs[3].ID] = true
	sf, err := OpenSegFile(context.Background(), src, "movie.mkv", segs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sf.ReadAt(make([]byte, 10), 3500); !errors.Is(err, ErrMissing) {
		t.Errorf("read of missing article: %v", err)
	}
	if err := sf.Check(context.Background(), 4); !errors.Is(err, ErrMissing) {
		t.Errorf("check passed a damaged file: %v", err)
	}
}

func TestParseNZB(t *testing.T) {
	doc := `<?xml version="1.0" encoding="utf-8"?>
<nzb xmlns="http://www.newzbin.com/DTD/2003/nzb">
 <head><meta type="password">secret</meta></head>
 <file poster="p" date="1" subject='[1/2] - "Movie.2024.1080p.WEB-DL.mkv" yEnc (1/2)'>
  <groups><group>alt.binaries.test</group></groups>
  <segments>
   <segment bytes="20" number="2">b@x</segment>
   <segment bytes="10" number="1">&lt;a@x&gt;</segment>
   <segment bytes="10" number="1">dup@x</segment>
  </segments>
 </file>
 <file subject="empty"><segments></segments></file>
</nzb>`
	n, err := ParseNZB(strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	if n.Password != "secret" || len(n.Files) != 1 {
		t.Fatalf("nzb = %+v", n)
	}
	f := n.Files[0]
	if f.Name != "Movie.2024.1080p.WEB-DL.mkv" || len(f.Segments) != 2 || f.Segments[0].ID != "a@x" || f.Bytes() != 30 {
		t.Errorf("file = %+v", f)
	}
}

func TestOpenPicksVideoOverSample(t *testing.T) {
	movie := randomData(9000)
	sample := randomData(500)
	src, segs := newFake("Movie.mkv", movie, []int{3000, 3000, 3000})
	s2, ssegs := newFake("Movie.sample.mkv", sample, []int{500})
	for k, v := range s2.arts {
		src.arts[k] = v
	}
	nzb := &NZB{Files: []File{{Name: "Movie.sample.mkv", Segments: ssegs}, {Name: "Movie.mkv", Segments: segs}}}
	m, err := Open(context.Background(), src, nzb, Target{})
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "Movie.mkv" || m.Size != 9000 {
		t.Errorf("picked %s (%d)", m.Name, m.Size)
	}
	if err := m.Check(context.Background()); err != nil {
		t.Error(err)
	}
}

func TestObfuscatedNamesUseYEnc(t *testing.T) {
	movie := randomData(4000)
	src, segs := newFake("Real.Movie.mkv", movie, []int{2000, 2000})
	nzb := &NZB{Files: []File{{Name: "a8f7d6e5c4b3", Segments: segs}}}
	m, err := Open(context.Background(), src, nzb, Target{})
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "Real.Movie.mkv" {
		t.Errorf("name %q", m.Name)
	}
}

func TestRARVolumeOrder(t *testing.T) {
	files := []File{{Name: "x.r01"}, {Name: "x.rar"}, {Name: "x.r00"}, {Name: "y.part2.rar"}}
	set := biggestRARSet(files, Target{})
	var got []string
	for _, f := range set {
		got = append(got, f.Name)
	}
	if strings.Join(got, ",") != "x.rar,x.r00,x.r01" {
		t.Errorf("order %v", got)
	}
}

func TestDiskCache(t *testing.T) {
	dir := t.TempDir()
	d := newDiskCache()
	if err := d.Configure(dir, 3000); err != nil {
		t.Fatal(err)
	}
	a := &Article{Data: bytes.Repeat([]byte("x"), 1000), Begin: 5000, FileSize: 99999, Name: "movie.mkv"}
	d.put("a@x", a)
	waitFor(t, func() bool { used, _ := d.Used(); return used > 0 })
	got := d.get("a@x")
	if got == nil || got.Begin != 5000 || got.FileSize != 99999 || got.Name != "movie.mkv" || len(got.Data) != 1000 {
		t.Fatalf("read back %+v", got)
	}
	// Over the limit the least recently used article goes.
	for _, id := range []string{"b@x", "c@x", "d@x"} {
		d.put(id, a)
	}
	waitFor(t, func() bool { return d.get("d@x") != nil })
	if used, max := d.Used(); used > max {
		t.Errorf("used %d over max %d", used, max)
	}
	// A restart finds what is on disk.
	d2 := newDiskCache()
	if err := d2.Configure(dir, 3000); err != nil {
		t.Fatal(err)
	}
	if d2.get("d@x") == nil {
		t.Error("cache lost across restart")
	}
}

// Each article has its own clock, from when it was saved; reading it or
// restarting does not reset it.
func TestDiskCacheExpiresEachArticle(t *testing.T) {
	dir := t.TempDir()
	d := newDiskCache()
	d.Configure(dir, 1<<20)
	a := &Article{Data: bytes.Repeat([]byte("x"), 1000)}
	d.put("old@x", a)
	d.put("new@x", a)
	waitFor(t, func() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.order.Len() == 2 })
	path := func(id string) string { return filepath.Join(dir, "articles", diskName(id)) }
	saved := time.Now().Add(-5 * time.Hour)
	if err := os.Chtimes(path("old@x"), saved, saved); err != nil {
		t.Fatal(err)
	}
	d = newDiskCache() // a restart
	d.Configure(dir, 1<<20)
	d.expire(time.Now())
	if d.get("old@x") == nil {
		t.Fatal("deleted before 6 hours")
	}
	d.expire(time.Now().Add(61 * time.Minute))
	if d.get("old@x") != nil || d.get("new@x") == nil {
		t.Fatal("only the article past 6 hours should go")
	}
	if _, err := os.Stat(path("old@x")); !os.IsNotExist(err) {
		t.Error("the file is still on disk")
	}
	if used, _ := d.Used(); used <= 0 || used > 1500 {
		t.Errorf("used %d after one of two went", used)
	}
}

func TestDiskCacheEmptiesWhenOffOrMoved(t *testing.T) {
	for name, next := range map[string]func(d *diskCache, dir string){
		"off":   func(d *diskCache, dir string) { d.Configure(dir, 0) },
		"moved": func(d *diskCache, dir string) { d.Configure(t.TempDir(), 1<<20) },
	} {
		dir := t.TempDir()
		d := newDiskCache()
		d.Configure(dir, 1<<20)
		d.put("a@x", &Article{Data: []byte("x")})
		waitFor(t, func() bool { used, _ := d.Used(); return used > 0 })
		other := filepath.Join(dir, "articles", "mine.txt")
		os.WriteFile(other, []byte("keep"), 0o644)
		next(d, dir)
		if _, err := os.Stat(filepath.Join(dir, "articles", diskName("a@x"))); !os.IsNotExist(err) {
			t.Errorf("%s: the article is still on disk", name)
		}
		if _, err := os.Stat(other); err != nil {
			t.Errorf("%s: a file that is not the cache's was deleted", name)
		}
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func TestReadaheadFollowsReadRate(t *testing.T) {
	part := int64(750_000)
	f := &SegFile{part: part, now: nil}
	clock := time.Unix(0, 0)
	f.now = func() time.Time { return clock }
	if got := f.Readahead(); got != minReadahead {
		t.Fatalf("before any read: %d, want %d", got, minReadahead)
	}
	feed := func(bytesPerSec int, seconds int) {
		for range seconds * 4 {
			f.observe(bytesPerSec / 4)
			clock = clock.Add(250 * time.Millisecond)
		}
	}
	feed(100_000, 10) // a trickle: the floor holds
	if got := f.Readahead(); got != minReadahead {
		t.Fatalf("slow reads: %d, want %d", got, minReadahead)
	}
	f.rate = 0
	feed(1_000_000, 20) // ~8 Mbit/s web release: 30 s ahead is 40 articles
	if got := f.Readahead(); got < 36 || got > 44 {
		t.Fatalf("1 MB/s: %d articles, want about 40", got)
	}
	feed(10_000_000, 30) // 4K remux: capped by memory
	if got, max := f.Readahead(), int(maxAheadBytes/part); got != max {
		t.Fatalf("10 MB/s: %d articles, want the cap %d", got, max)
	}
}

// After a jump the readahead starts small again and doubles every second
// while the reads carry on, instead of sending the whole high-rate window at
// once.
func TestReadaheadRampsAfterAJump(t *testing.T) {
	part := int64(750_000)
	clock := time.Unix(0, 0)
	f := &SegFile{part: part, rate: 10_000_000, ahead: map[int]time.Time{}} // steady 4K playback
	f.now = func() time.Time { return clock }
	full := int(maxAheadBytes / part)
	if got := f.Readahead(); got != full {
		t.Fatalf("rate depth %d, want the cap %d", got, full)
	}
	read := func(off int64) int {
		f.follow(off, 1<<20)
		return f.depth()
	}
	if got := read(0); got != minReadahead {
		t.Fatalf("first read: %d, want %d", got, minReadahead)
	}
	// Fast reads in the first second (a player filling its buffer): still small.
	off := int64(1 << 20)
	for range 10 {
		clock = clock.Add(50 * time.Millisecond)
		if got := read(off); got != minReadahead {
			t.Fatalf("first second: %d, want %d", got, minReadahead)
		}
		off += 1 << 20
	}
	want := minReadahead
	for range 3 {
		clock = clock.Add(rampStep)
		want *= 2
		if got := read(off); got != min(want, full) {
			t.Fatalf("carrying on: %d, want %d", got, min(want, full))
		}
		off += 1 << 20
	}
	clock = clock.Add(5 * rampStep)
	if got := read(off); got != full {
		t.Fatalf("steady again: %d, want the cap %d", got, full)
	}
	off += 1 << 20
	// Seek far ahead: back to the floor, not the whole window.
	if got := read(off + 500<<20); got != minReadahead {
		t.Fatalf("after a jump: %d, want %d", got, minReadahead)
	}
	// A small skip (within two articles) is still carrying on.
	clock = clock.Add(rampStep)
	if got := read(off + 500<<20 + 1<<20 + part); got != 2*minReadahead {
		t.Fatalf("small skip: %d, want %d", got, 2*minReadahead)
	}
	// Going back is a jump too.
	if got := read(0); got != minReadahead {
		t.Fatalf("rewind: %d, want %d", got, minReadahead)
	}
	// A slow web release keeps its own smaller depth: the ramp only caps.
	f.rate = 1_000_000
	clock = clock.Add(10 * rampStep)
	if got, rate := read(f.next), f.Readahead(); got != rate {
		t.Fatalf("slow release: depth %d, want rate depth %d", got, rate)
	}
}

// A jump calls off the readahead still running for the old position, and
// lets those articles be read ahead again later.
func TestJumpCancelsOldReadahead(t *testing.T) {
	started, cancelled := make(chan string, 64), make(chan string, 64)
	src := fetchCtxFunc(func(ctx context.Context, id string, urgent bool) (*Article, error) {
		if urgent {
			var n int64
			fmt.Sscan(id, &n)
			return &Article{Data: make([]byte, 10), FileSize: 1000, Begin: n * 10, Name: "x.mkv"}, nil
		}
		started <- id
		<-ctx.Done()
		cancelled <- id
		return nil, ctx.Err()
	})
	segs := make([]Segment, 100)
	for i := range segs {
		segs[i].ID = fmt.Sprint(i)
	}
	f, err := OpenSegFile(context.Background(), src, "x.mkv", segs)
	if err != nil {
		t.Fatal(err)
	}
	play("x", []*SegFile{f})
	buf := make([]byte, 10)
	if _, err := f.ReadAt(buf, 0); err != nil {
		t.Fatal(err)
	}
	for range minReadahead {
		<-started
	}
	if _, err := f.ReadAt(buf, 900); err != nil { // jump
		t.Fatal(err)
	}
	for range minReadahead {
		select {
		case <-cancelled:
		case <-time.After(2 * time.Second):
			t.Fatal("old readahead not cancelled")
		}
	}
	f.mu.Lock()
	n := len(f.ahead)
	f.mu.Unlock()
	if n > minReadahead {
		t.Fatalf("old readahead still marked: %d entries", n)
	}
}

// A reader waiting on a shared fetch that gets called off fetches for itself.
func TestCalledOffSharedFetchIsRetried(t *testing.T) {
	c := newCache(1 << 20)
	owner, cancel := context.WithCancel(context.Background())
	inOwner := make(chan struct{})
	go func() {
		_, _ = c.do(owner, "a", func() (*Article, error) {
			close(inOwner)
			<-owner.Done()
			return nil, owner.Err()
		})
	}()
	<-inOwner
	done := make(chan error, 1)
	go func() {
		a, err := c.do(context.Background(), "a", func() (*Article, error) {
			return &Article{Data: []byte("ok")}, nil
		})
		if err == nil && string(a.Data) != "ok" {
			err = fmt.Errorf("got %q", a.Data)
		}
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter stuck")
	}
}

type fetchCtxFunc func(ctx context.Context, id string, urgent bool) (*Article, error)

func (f fetchCtxFunc) Fetch(ctx context.Context, id string, urgent bool) (*Article, error) {
	return f(ctx, id, urgent)
}

// Both setups used to be refused by the pool, which kept the server from
// starting again.
func TestPoolAcceptsOddProviderSetups(t *testing.T) {
	pr := func(name string, backfill bool) config.UsenetProvider {
		return config.UsenetProvider{Name: name, Host: "127.0.0.1", Port: 1, Connections: 1, Enabled: true, Backfill: backfill}
	}
	for what, list := range map[string][]config.UsenetProvider{
		"only backfill": {pr("a", true)},
		"same name":     {pr("a", false), pr("a", false), pr("a (2)", true)},
	} {
		p := &Pool{cache: newCache(1)}
		if err := p.Configure(context.Background(), list, ""); err != nil || !p.Ready() {
			t.Errorf("%s: %v", what, err)
		}
		p.Close()
	}
}

// A second viewing reads ahead again: the cache may have dropped it all.
func TestReadaheadRunsAgainLater(t *testing.T) {
	var mu sync.Mutex
	fetched := 0
	src := fetchFunc(func(id string) (*Article, error) {
		mu.Lock()
		fetched++
		mu.Unlock()
		return &Article{Data: make([]byte, 10), FileSize: 100, Name: "x.mkv"}, nil
	})
	segs := make([]Segment, 10)
	f, err := OpenSegFile(context.Background(), src, "x.mkv", segs)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	f.now = func() time.Time { return now }
	count := func(want int, what string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			mu.Lock()
			n := fetched
			mu.Unlock()
			if n == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d fetches, want %d", what, n, want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	count(1, "open")
	f.prefetch(1)
	count(1, "before it is chosen to play") // only the first article, read by Open
	play("x", []*SegFile{f})
	f.prefetch(1)
	count(1+minReadahead, "first read")
	f.prefetch(1)
	time.Sleep(20 * time.Millisecond)
	count(1+minReadahead, "read again at once")
	now = now.Add(aheadAgain)
	f.prefetch(1)
	count(1+2*minReadahead, "read again later")
}

type fetchFunc func(id string) (*Article, error)

func (f fetchFunc) Fetch(_ context.Context, id string, _ bool) (*Article, error) { return f(id) }

func TestParseLatin1NZB(t *testing.T) {
	doc := "<?xml version=\"1.0\" encoding=\"iso-8859-1\"?>\n<nzb xmlns=\"http://www.newzbin.com/DTD/2003/nzb\"><file subject=\"[1/1] - &quot;Caf\xe9.mkv&quot; yEnc (1/1)\"><segments><segment bytes=\"10\" number=\"1\">a@b</segment></segments></file></nzb>"
	nzb, err := ParseNZB(strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	if len(nzb.Files) != 1 || nzb.Files[0].Name != "Café.mkv" {
		t.Errorf("files = %+v", nzb.Files)
	}
}
