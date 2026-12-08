package usenet

import (
	"context"
	"errors"
	"log/slog"
	"sync"
)

// An article gone from every provider no longer ends a film: a gap that
// real articles bound on both sides is played as zeros, a moment of broken
// picture or sound instead of a stopped stream. The limits follow Ether's
// (one article at most per gap, two gaps per 32 MiB, 16 gaps and 8 MiB per
// film); past them the read fails as before, and the play moves to another
// copy of the release. Only the played media gets this, never the health
// check or the archive listing, and zeros are never cached.
const (
	maxGap      = 1 << 20
	maxGaps     = 16
	maxGapBytes = 8 << 20
	burstGaps   = 2
	burstSpan   = 32 << 20
)

// holes is one film's allowance, shared by the volumes it is read from.
type holes struct {
	name string

	mu      sync.Mutex
	decided map[*SegFile]map[int]bool // per volume and article: the first answer stands
	at      map[*SegFile][]int64      // where this volume's gaps are
	count   int
	bytes   int64
}

// play marks the volumes of the media chosen to play: reads now start
// readahead, and may pass missing articles. Before (archive listing, health
// check) neither happens, so opening a 38-volume set does not fill every
// connection with articles nobody asked for.
func play(name string, sfs []*SegFile) {
	h := &holes{name: name, decided: map[*SegFile]map[int]bool{}, at: map[*SegFile][]int64{}}
	for _, sf := range sfs {
		sf.mu.Lock()
		sf.holes = h
		sf.mu.Unlock()
	}
}

func (h *holes) allow(f *SegFile, i int, begin, n int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if ok, seen := h.decided[f][i]; seen {
		return ok
	}
	near := 0
	for _, at := range h.at[f] {
		if at > begin-burstSpan && at < begin+burstSpan {
			near++
		}
	}
	ok := n <= maxGap && h.count < maxGaps && h.bytes+n <= maxGapBytes && near < burstGaps
	if h.decided[f] == nil {
		h.decided[f] = map[int]bool{}
	}
	h.decided[f][i] = ok
	if ok {
		h.count++
		h.bytes += n
		h.at[f] = append(h.at[f], begin)
		slog.Warn("usenet: an article is gone from every provider; playing past it", "title", h.name,
			"file", f.Name, "offset", begin, "bytes", n, "gaps", h.count)
	} else {
		slog.Warn("usenet: too many articles missing to play past", "title", h.name, "file", f.Name, "gaps", h.count)
	}
	return ok
}

// conceal stands in for missing article i when the articles on both sides
// are there and the allowance permits: zeros over exactly the gap between
// them. ok is false when the read must fail.
func (f *SegFile) conceal(ctx context.Context, i int, off int64, err error) (*Article, bool) {
	f.mu.Lock()
	h := f.holes
	f.mu.Unlock()
	if h == nil || !errors.Is(err, ErrMissing) || i <= 0 || i >= len(f.segs)-1 {
		return nil, false
	}
	prev, perr := f.article(ctx, i-1, true)
	next, nerr := f.article(ctx, i+1, true)
	if perr != nil || nerr != nil {
		return nil, false
	}
	begin, end := prev.Begin+int64(len(prev.Data)), next.Begin
	if end <= begin || off < begin || off >= end || !h.allow(f, i, begin, end-begin) {
		return nil, false
	}
	return &Article{Data: make([]byte, end-begin), FileSize: f.size, Begin: begin}, true
}
