package usenet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
)

// readahead is how many articles past a read are fetched in the background
// (about 6 MB with typical 750 KB articles).
const readahead = 8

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
	begin map[int]int64 // known start offsets by segment index
	lens  map[int]int64
	ahead map[int]bool // readahead already started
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
		begin: map[int]int64{0: 0}, lens: map[int]int64{0: int64(len(a.Data))}, ahead: map[int]bool{}}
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
	a, err := f.src.Fetch(ctx, f.segs[i].ID, urgent)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.begin[i], f.lens[i] = a.Begin, int64(len(a.Data))
	f.mu.Unlock()
	return a, nil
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
	if last >= 0 {
		f.prefetch(last + 1)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// prefetch fetches the next articles in the background, once each.
func (f *SegFile) prefetch(from int) {
	for i := from; i < from+readahead && i < len(f.segs); i++ {
		f.mu.Lock()
		started := f.ahead[i]
		f.ahead[i] = true
		f.mu.Unlock()
		if !started {
			go f.article(context.Background(), i, false)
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
