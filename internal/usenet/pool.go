package usenet

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/javi11/nntppool/v5"

	"github.com/zab1996/clyde-instant/internal/config"
)

// ErrMissing means an article is gone from every provider, backfill
// included: proof the release is damaged, not a passing fault.
var ErrMissing = errors.New("usenet: article missing on every provider")

// ErrNoProviders means no enabled Usenet provider is configured.
var ErrNoProviders = errors.New("usenet: no provider configured")

// fetchTimeout bounds one article fetch, retries across providers included.
const fetchTimeout = 60 * time.Second

// Article is one decoded article and where it sits in its file.
type Article struct {
	Data     []byte
	FileSize int64  // whole file, from =ybegin
	Begin    int64  // 0-based offset of Data in the file, from =ypart
	Name     string // file name from =ybegin (real even when the subject is obfuscated)
}

// Pool fetches articles. Main providers share the load by measured speed
// (balanced) or are filled in priority order; backfill providers are asked
// only when every main provider answered "no such article".
type Pool struct {
	mu     sync.RWMutex
	client *nntppool.Client
	cache  *cache
	disk   *diskCache
}

// NewPool makes an empty pool; Configure gives it providers.
func NewPool(cacheBytes int64) *Pool {
	p := &Pool{cache: newCache(cacheBytes), disk: newDiskCache()}
	go p.logStats()
	return p
}

// ConfigureCache sets the disk cache folder and size (0 GB turns it off).
func (p *Pool) ConfigureCache(dir string, maxGB int) error {
	return p.disk.Configure(dir, int64(maxGB)<<30)
}

// CacheUsed reports the disk cache's use and limit in bytes.
func (p *Pool) CacheUsed() (used, max int64) { return p.disk.Used() }

// Configure replaces the providers. In-flight fetches on the old client
// finish or fail; new fetches use the new one. mode "priority" fills
// providers in priority order; anything else balances by measured speed.
func (p *Pool) Configure(ctx context.Context, providers []config.UsenetProvider, mode string) error {
	var list []config.UsenetProvider
	for _, pr := range providers {
		if pr.Enabled {
			list = append(list, pr)
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Backfill != list[j].Backfill {
			return !list[i].Backfill
		}
		return list[i].Priority < list[j].Priority
	})
	var next *nntppool.Client
	if len(list) > 0 {
		// nntppool refuses a setup without a main provider and two providers
		// of one name; neither is a reason to stream nothing.
		allBackfill := list[0].Backfill // main providers sort first
		names := map[string]bool{}
		var cfgs []nntppool.Provider
		for _, pr := range list {
			for base, n := pr.Name, 2; names[pr.Name]; n++ {
				pr.Name = fmt.Sprintf("%s (%d)", base, n)
			}
			names[pr.Name] = true
			addr := net.JoinHostPort(pr.Host, strconv.Itoa(pr.Port))
			c := nntppool.Provider{Host: addr, Name: pr.Name, Connections: pr.Connections,
				Auth: nntppool.Auth{Username: pr.Username, Password: pr.Password}, Backup: pr.Backfill && !allBackfill}
			if pr.TLS {
				c.TLSConfig = &tls.Config{ServerName: pr.Host, ClientSessionCache: tls.NewLRUClientSessionCache(0)}
			}
			cfgs = append(cfgs, c)
		}
		opts := []nntppool.ClientOption{nntppool.WithDispatchStrategy(nntppool.DispatchRoundRobin), nntppool.WithSpeedAwareDispatch(true)}
		if mode == "priority" {
			opts = []nntppool.ClientOption{nntppool.WithDispatchStrategy(nntppool.DispatchFIFO)}
		}
		var err error
		if next, err = nntppool.NewClient(context.WithoutCancel(ctx), cfgs, opts...); err != nil {
			return fmt.Errorf("usenet pool: %w", err)
		}
	}
	p.mu.Lock()
	old := p.client
	p.client = next
	p.mu.Unlock()
	if old != nil {
		go old.Close()
	}
	slog.Info("usenet providers configured", "providers", len(list), "mode", map[bool]string{true: "priority", false: "balanced"}[mode == "priority"])
	for _, pr := range list {
		slog.Info("usenet provider set up", "provider", pr.Name, "host", pr.Host, "port", pr.Port, "tls", pr.TLS,
			"connections", pr.Connections, "priority", pr.Priority, "backfill", pr.Backfill)
	}
	return nil
}

// Ready reports whether any provider is configured.
func (p *Pool) Ready() bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.client != nil
}

// Fetch returns a decoded article, from the cache when it was read before.
// urgent reads (a player waiting) jump ahead of readahead and checks.
func (p *Pool) Fetch(ctx context.Context, id string, urgent bool) (*Article, error) {
	if a := p.cache.get(id); a != nil {
		return a, nil
	}
	return p.cache.do(ctx, id, func() (*Article, error) {
		if a := p.disk.get(id); a != nil {
			p.cache.put(id, a)
			return a, nil
		}
		p.mu.RLock()
		c := p.client
		p.mu.RUnlock()
		if c == nil {
			return nil, ErrNoProviders
		}
		lane := nntppool.LaneNormal
		if urgent {
			lane = nntppool.LanePriority
		}
		// The player's fetches are detached: other readers may be waiting on
		// them. Readahead follows its own context, so a jump can call off
		// what's no longer needed (waiters then fetch for themselves).
		base := context.WithoutCancel(ctx)
		if !urgent {
			base = ctx
		}
		fctx, cancel := context.WithTimeout(base, fetchTimeout)
		defer cancel()
		body, err := c.Fetch(fctx, nntppool.Req{MessageID: id, Lane: lane})
		if err != nil {
			if errors.Is(err, nntppool.ErrArticleNotFound) {
				return nil, fmt.Errorf("%w: <%s>", ErrMissing, id)
			}
			return nil, err
		}
		if body.YEnc.FileSize == 0 && body.YEnc.PartSize == 0 {
			return nil, fmt.Errorf("usenet: <%s> is not yEnc encoded", id)
		}
		a := &Article{Data: body.Bytes, FileSize: body.YEnc.FileSize, Begin: body.YEnc.PartBegin, Name: body.YEnc.FileName}
		p.cache.put(id, a)
		p.disk.put(id, a)
		return a, nil
	})
}

// Close disconnects from every provider.
func (p *Pool) Close() {
	p.mu.Lock()
	c := p.client
	p.client = nil
	p.mu.Unlock()
	if c != nil {
		c.Close()
	}
}
