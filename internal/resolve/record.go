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

	mu *sync.Mutex
}

type Ranked struct {
	Title  string
	SizeGB float64
	Score  rank.Breakdown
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
