package usenet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// Readahead follows the player: it keeps about aheadSeconds of what the
// player reads per second in flight, never fewer than minReadahead articles
// (about 6 MB with typical 750 KB articles) and never more than
// maxAheadBytes per file, so a 4K remux reads far ahead and a 1080p web
// release does not hold memory it does not need.
//
// After a jump (seek, resume, scrub) the depth starts again at minReadahead
// and doubles every rampStep while the reads carry on, up to what the read
// rate asks for, and the readahead still downloading for the old position
// is cancelled. Without that, a jump right after steady playback left up to
// 64 MB of readahead for the old spot downloading, plus a full new window,
// and the few articles the player was waiting for shared the line with all
// of it (a 16 MB seek took 1.3-3.4 s instead of 0.6-1 s).
const (
	minReadahead  = 8
	aheadSeconds  = 30
	maxAheadBytes = 64 << 20
	rateWindow    = 2 * time.Second
	aheadAgain    = 2 * time.Minute
	rampStep      = time.Second
)

// fetcher is what a segment file reads articles through (the Pool, or a
// fake in tests).
type fetcher interface {
	Fetch(ctx context.Context, id string, urgent bool) (*Article, error)
}

// SegFile is one file of an NZB as a seekable byte range. Its size and the
// typical article size come from the first article; where a later article
// starts is checked against its own =ypart offset, so uneven posts are
// still read correctly, just with a few more fetches to find a position.
type SegFile struct {
	Name string
	src  fetcher
	segs []Segment
	size int64
	part int64 // decoded size of a full article

	mu    sync.Mutex
	ahead map[int]time.Time // when an article's readahead last started
	holes *holes            // set for played media: see holes.go

	// where the last read ended, and when the reads last jumped
	next   int64
	jumped time.Time
	// readahead for the current position; cancelled on a jump
	aheadCtx  context.Context
	aheadStop context.CancelFunc

	// read rate, for the readahead depth
	winStart time.Time
	winBytes int64
	rate     float64 // bytes per second, smoothed
	now      func() time.Time
}

// OpenSegFile reads the first article to learn the file's layout.
func OpenSegFile(ctx context.Context, src fetcher, name string, segs []Segment) (*SegFile, error) {
	if len(segs) == 0 {
		return nil, errors.New("usenet: file has no articles")
	}
	a, err := src.Fetch(ctx, segs[0].ID, true)
	if err != nil {
		return nil, err
	}
	if a.Name != "" && !looksUseful(name) {
		name = a.Name
	}
	f := &SegFile{Name: name, src: src, segs: segs, size: a.FileSize, part: int64(len(a.Data)),
		ahead: map[int]time.Time{}}
	if f.size <= 0 {
		f.size = f.part
	}
	if f.part <= 0 {
		return nil, fmt.Errorf("usenet: %s: empty first article", name)
	}
	return f, nil
}

// Size is the decoded file size.
func (f *SegFile) Size() int64 { return f.size }

func (f *SegFile) article(ctx context.Context, i int, urgent bool) (*Article, error) {
	return f.src.Fetch(ctx, f.segs[i].ID, urgent)
}

// locate finds the article holding off: a guess from the typical article
// size, corrected by the offsets the articles report.
func (f *SegFile) locate(ctx context.Context, off int64) (int, *Article, error) {
	i := int(off / f.part)
	for step := 0; step < 64; step++ {
		if i < 0 {
			i = 0
		}
		if i >= len(f.segs) {
			i = len(f.segs) - 1
		}
		a, err := f.article(ctx, i, true)
		if err != nil {
			if z, ok := f.conceal(ctx, i, off, err); ok {
				return i, z, nil
			}
			return 0, nil, err
		}
		end := a.Begin + int64(len(a.Data))
		switch {
		case off < a.Begin && i > 0:
			// Jump by the distance in articles, at least one.
			i -= max(1, int((a.Begin-off)/f.part))
		case off >= end && i < len(f.segs)-1:
			i += max(1, int((off-end)/f.part))
		case off >= a.Begin && off < end:
			return i, a, nil
		default:
			return 0, nil, fmt.Errorf("usenet: %s: no article holds offset %d", f.Name, off)
		}
	}
	return 0, nil, fmt.Errorf("usenet: %s: could not find offset %d", f.Name, off)
}

// ReadAt reads len(p) bytes at off, fetching articles as needed and
// starting readahead after the last one read.
func (f *SegFile) ReadAt(p []byte, off int64) (int, error) {
	return f.ReadAtContext(context.Background(), p, off)
}

func (f *SegFile) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	if off >= f.size {
		return 0, io.EOF
	}
	f.follow(off, int64(len(p)))
	n := 0
	last := -1
	for n < len(p) && off < f.size {
		i, a, err := f.locate(ctx, off)
		if err != nil {
			return n, err
		}
		c := copy(p[n:], a.Data[off-a.Begin:])
		n += c
		off += int64(c)
		last = i
	}
	f.observe(n)
	if last >= 0 {
		f.prefetch(last + 1)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (f *SegFile) clock() time.Time {
	if f.now != nil {
		return f.now()
	}
	return time.Now()
}

// observe counts bytes handed to the player and updates the read rate once
// per window (smoothed, so one burst does not swing it).
func (f *SegFile) observe(n int) {
	now := f.clock()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.winStart.IsZero() {
		f.winStart = now
	}
	f.winBytes += int64(n)
	if el := now.Sub(f.winStart); el >= rateWindow {
		inst := float64(f.winBytes) / el.Seconds()
		if f.rate == 0 {
			f.rate = inst
		} else {
			f.rate = 0.7*f.rate + 0.3*inst
		}
		f.winStart, f.winBytes = now, 0
	}
}

// follow notes a read at off: one that doesn't carry on from where the last
// read ended (give or take two articles) restarts the readahead ramp.
func (f *SegFile) follow(off, n int64) {
	now := f.clock()
	f.mu.Lock()
	defer f.mu.Unlock()
	if d := off - f.next; f.jumped.IsZero() || d < -2*f.part || d > 2*f.part {
		f.jumped = now
		if f.aheadStop != nil {
			// The old position's readahead is no use now: stop it, and let
			// those articles be read ahead again if the player goes back.
			f.aheadStop()
			f.aheadCtx, f.aheadStop = nil, nil
			f.ahead = map[int]time.Time{}
		}
	}
	f.next = off + n
}

// depth is how many articles to fetch past a read now: the rate-based
// Readahead, capped by the ramp since the last jump (minReadahead, doubled
// every rampStep).
func (f *SegFile) depth() int {
	d := f.Readahead()
	f.mu.Lock()
	jumped := f.jumped
	f.mu.Unlock()
	if jumped.IsZero() {
		return d
	}
	steps := min(int(f.clock().Sub(jumped)/rampStep), 10)
	return min(d, minReadahead<<steps)
}

// Readahead is how many articles the read rate asks to keep fetched ahead.
func (f *SegFile) Readahead() int {
	f.mu.Lock()
	rate := f.rate
	f.mu.Unlock()
	n := int(rate * aheadSeconds / float64(f.part))
	return max(minReadahead, min(n, int(maxAheadBytes/f.part)))
}

// prefetch fetches the next articles in the background. An article is asked
// for again only after aheadAgain: by then a rewind or a second viewing may
// need it when the cache has already dropped it.
func (f *SegFile) prefetch(from int) {
	f.mu.Lock()
	playing := f.holes != nil
	if playing && f.aheadCtx == nil {
		f.aheadCtx, f.aheadStop = context.WithCancel(context.Background())
	}
	ctx := f.aheadCtx
	f.mu.Unlock()
	if !playing {
		return
	}
	depth := f.depth()
	now := f.clock()
	for i := from; i < from+depth && i < len(f.segs); i++ {
		f.mu.Lock()
		due := now.Sub(f.ahead[i]) >= aheadAgain
		if due {
			f.ahead[i] = now
		}
		f.mu.Unlock()
		if due {
			// A failure shows up when the player gets there.
			go func() { _, _ = f.article(ctx, i, false) }()
		}
	}
}

// Check reads whole articles spread over the file (first, middle, last and
// a few between). Providers often say an article exists (STAT) and then
// fail to send it, so only a real body read proves the file plays.
func (f *SegFile) Check(ctx context.Context, samples int) error {
	idx := map[int]bool{0: true, len(f.segs) - 1: true}
	for k := 1; k < samples; k++ {
		idx[k*(len(f.segs)-1)/samples] = true
	}
	errs := make(chan error, len(idx))
	for i := range idx {
		go func(i int) {
			_, err := f.article(ctx, i, false)
			errs <- err
		}(i)
	}
	var first error
	for range idx {
		if err := <-errs; err != nil && first == nil {
			first = err
		}
	}
	return first
}
