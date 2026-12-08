package resolve

import (
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/rank"
)

// Record is what one resolve did, for the "why this release" view.
type Record struct {
	ID       int
	Movie    string
	Year     int
	Version  string
	At       time.Time
	Took     time.Duration
	Scraped  int
	Ranked   []Ranked
	Rejected []Rejected
	Attempts []Attempt
	Chosen   string
	Provider string
	Err      string

	// Client is the kind of client the pick was narrowed for ("browser"),
	// "" for the Version's own pick. TopPick is then what the Version alone
	// would have played, and TopPickWhy why the client did not get it.
	Client     string
	TopPick    string
	TopPickWhy string

	// FallbackFrom is the Version that played nothing, when this resolve
	// used its fallback Version; FallbackWhy says why.
	FallbackFrom, FallbackWhy string
	// Next is the fallback Version that was tried after this one failed.
	Next string

	// Late are the scrapers that were too slow to be waited for.
	Late []string

	// Key names the title for pinning (TitleKey); Pinned is the release
	// pinned to it, "" for none, and PinFound whether it was among the kept.
	Key, Pinned string
	PinFound    bool

	mu *sync.Mutex
}

type Ranked struct {
	Title  string
	SizeGB float64
	Score  rank.Breakdown
	On     string  // where it was found: debrid, Usenet, debrid + Usenet
	Bonus  float64 // added for the client (browser: MP4, AAC names)
}

type Rejected struct {
	Title, Reason string
}

type Attempt struct {
	Release, Provider, Result string // Result "" means it worked
}

func (r *Record) attempt(release, provider, result string) {
	if r == nil || r.mu == nil {
		return
	}
	r.mu.Lock()
	r.Attempts = append(r.Attempts, Attempt{release, provider, result})
	r.mu.Unlock()
}

const keepRecords = 50

type records struct {
	mu   sync.Mutex
	next int
	list []*Record
}

func (rs *records) add(r *Record) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.next++
	r.ID = rs.next
	rs.list = append(rs.list, r)
	if len(rs.list) > keepRecords {
		rs.list = rs.list[len(rs.list)-keepRecords:]
	}
}

// Records returns the most recent resolves, newest first.
func (r *Resolver) Records() []Record {
	r.records.mu.Lock()
	defer r.records.mu.Unlock()
	out := make([]Record, 0, len(r.records.list))
	for i := len(r.records.list) - 1; i >= 0; i-- {
		rec := r.records.list[i]
		rec.mu.Lock()
		c := *rec
		c.Attempts = append([]Attempt(nil), rec.Attempts...)
		rec.mu.Unlock()
		c.mu = nil
		out = append(out, c)
	}
	return out
}

// explainTopPick says why a narrowed pick is not the Version's own top
// release: dropped by name (HEVC, Dolby audio...), turned down after a
// probe, or outranked once the client's bonuses were added.
func (r *Record) explainTopPick(cands []*rank.Candidate) {
	if r.TopPick == "" || r.TopPick == r.Chosen {
		return
	}
	for _, c := range cands {
		if c.Title == r.TopPick && c.Reason != "" {
			r.TopPickWhy = c.Reason
			return
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.Attempts {
		if a.Release == r.TopPick && a.Result != "" {
			r.TopPickWhy = a.Result
			return
		}
	}
	r.TopPickWhy = "ranked lower once the browser bonus was added: files a browser plays with nothing done to them (MP4, AAC audio) go first"
}
