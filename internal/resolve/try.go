package resolve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/debrid"
	"github.com/zab1996/clyde-instant/internal/epmatch"
	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/scrape"
)

// Trying a release: on every account that may have it and on Usenet at once.

// trial is one resolve's attempts, over one or two rankings.
type trial struct {
	r    *Resolver
	rec  *Record
	v    rank.Version
	opts Options

	errs        []string
	count       int             // releases tried
	skipped     int             // releases Options.Skip left out
	refused     int             // working links Accept turned down
	over        bool            // Accept turned down as many as it may
	refusedHash map[string]bool // torrents Accept turned down, under any name
	tried       map[string]bool // torrents and NZBs already tried
}

func (t *trial) err() error {
	if t.over {
		return fmt.Errorf("none of the %d releases tried plays here: %s", t.refused, t.errs[len(t.errs)-1])
	}
	msg := fmt.Sprintf("none of the %d releases tried is playable", t.count)
	if t.skipped > 0 {
		msg += fmt.Sprintf(" (%d more were left out)", t.skipped)
	}
	if len(t.errs) > 0 {
		msg += ": " + strings.Join(t.errs, "; ")
	}
	return errors.New(msg)
}

// copyKey names a torrent or NZB whatever release name it was found under.
func copyKey(res *scrape.Result) string {
	if res.NZBURL != "" {
		return res.NZBURL
	}
	if res.InfoHash != "" {
		return strings.ToLower(res.InfoHash)
	}
	return res.TorrentURL
}

// untried leaves out what an earlier ranking already tried, and NZBs that
// broke during play.
func (t *trial) untried(options []*option) []*option {
	var out []*option
	for _, o := range options {
		for o.nzb != nil && t.r.isBroken(copyKey(o.nzb)) {
			t.rec.attempt(o.lead.Title, "usenet", "skipped: this copy broke during play")
			o.nzb = nil
			if len(o.spares) > 0 { // the same release from another indexer
				o.nzb, o.spares = o.spares[0], o.spares[1:]
			}
		}
		if o.torrent != nil && t.tried[copyKey(o.torrent)] {
			o.torrent = nil
		}
		if o.nzb != nil && t.tried[copyKey(o.nzb)] {
			o.nzb = nil
		}
		if o.torrent != nil || o.nzb != nil {
			out = append(out, o)
		}
	}
	return out
}

// run tries up to MaxCandidates options best first and returns the first that
// plays, with its score, or nil. Skipped ones do not count: what may play can
// be ranked below them.
func (t *trial) run(ctx context.Context, options []*option) (*Resolution, float64) {
	options = t.untried(options)
	for left := MaxCandidates; left > 0 && len(options) > 0 && !t.over && ctx.Err() == nil; {
		var batch []*option
		for len(options) > 0 && len(batch) < left {
			o := options[0]
			options = options[1:]
			if !t.skip(o) {
				batch = append(batch, o)
			}
		}
		before := t.count
		if out, score := t.batch(ctx, batch); out != nil {
			return out, score
		}
		left -= t.count - before
	}
	return nil, 0
}

// skip asks Options.Skip about a release and records a yes.
func (t *trial) skip(o *option) bool {
	if t.opts.Skip == nil {
		return false
	}
	why := t.opts.Skip(o.lead.Title, o.lead.File)
	if why == "" {
		return false
	}
	t.rec.attempt(o.lead.Title, "", "skipped: "+why)
	t.skipped++
	return true
}

// batch tries options in order; the account's cache check and the .torrent
// links are asked for all of them at once.
func (t *trial) batch(ctx context.Context, options []*option) (*Resolution, float64) {
	r, rec := t.r, t.rec
	for _, o := range options {
		if o.torrent != nil {
			t.tried[copyKey(o.torrent)] = true
		}
		if o.nzb != nil {
			t.tried[copyKey(o.nzb)] = true
		}
	}
	providers := r.providers()
	readLinks(ctx, options)
	var hashes []string
	for _, o := range options {
		if o.torrent != nil && o.hashed == nil && o.torrent.InfoHash != "" {
			hashes = append(hashes, o.torrent.InfoHash)
		}
	}
	checks := map[string]*cacheCheck{}
	for _, p := range providers {
		if bulk, ok := p.(debrid.InstantAvailabilityBulkProvider); ok {
			checks[p.Name()] = checkCached(ctx, p.Name(), bulk, hashes)
		}
	}
	for _, o := range options {
		c := o.lead
		if t.skip(o) {
			continue
		}
		t.count++
		if o.hashed != nil && o.torrent != nil {
			<-o.hashed
			t.tried[copyKey(o.torrent)] = true
		}
		if o.torrent != nil && t.refusedHash[strings.ToLower(o.torrent.InfoHash)] {
			if o.nzb == nil {
				rec.attempt(c.Title, "", "skipped: same torrent as a release already turned down")
				continue
			}
			o.torrent = nil
		}
		var eligible []debrid.Provider
		var res scrape.Result
		if o.torrent != nil && o.torrent.InfoHash == "" {
			rec.attempt(c.Title, "", "skipped: its .torrent link gave no hash")
		} else if o.torrent != nil {
			res = *o.torrent
			for _, p := range providers {
				if ok, why := rank.AccountAllows(res.Title, res.Filename, t.v, p.Name()); !ok {
					rec.attempt(c.Title, p.Name(), "skipped: "+why)
					continue
				}
				if r.blocked.has(p.Name(), res.InfoHash) {
					rec.attempt(c.Title, p.Name(), "skipped: the account said it is blocked")
					continue
				}
				eligible = append(eligible, p)
			}
		}
		out, attemptErrs := r.tryRelease(ctx, eligible, checks, res, o.nzb)
		if out != nil && out.Provider == "usenet" && o.nzb != nil {
			out.nzb = copyKey(o.nzb)
		}
		for prov, err := range attemptErrs {
			if errors.Is(err, errNotCached) {
				rec.attempt(c.Title, prov, err.Error())
				continue
			}
			if errors.Is(err, debrid.ErrBlocked) {
				r.blocked.add(prov, res.InfoHash)
			}
			t.errs = append(t.errs, fmt.Sprintf("%s via %s: %v", c.Title, prov, err))
			rec.attempt(c.Title, prov, err.Error())
			slog.Info("release not usable", "release", c.Title, "provider", prov, "err", err)
		}
		if out == nil {
			continue
		}
		out.Release, out.Score = c.Title, c.Score.Total
		if t.opts.Accept != nil {
			if err := t.opts.Accept(ctx, out); err != nil {
				for _, p := range eligible {
					if p.Name() == out.Provider {
						go remove(p, out) // nothing unplayed stays on the account
					}
				}
				if res.InfoHash != "" {
					t.refusedHash[strings.ToLower(res.InfoHash)] = true
				}
				rec.attempt(c.Title, out.Provider, "not playable here: "+err.Error())
				t.errs = append(t.errs, fmt.Sprintf("%s: %v", c.Title, err))
				t.refused++
				if t.over = t.opts.MaxAccept > 0 && t.refused >= t.opts.MaxAccept; t.over {
					return nil, 0
				}
				continue
			}
		}
		rec.attempt(c.Title, out.Provider, "")
		return out, c.Score.Total
	}
	return nil, 0
}

// readLinks starts reading the .torrent links of releases that came without a
// hash (Jackett). Only those releases wait for theirs.
func readLinks(ctx context.Context, options []*option) {
	for _, o := range options {
		if o.torrent == nil || o.torrent.InfoHash != "" || o.torrent.TorrentURL == "" {
			continue
		}
		o.hashed = make(chan struct{})
		go func(res *scrape.Result) {
			defer close(o.hashed)
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			h, err := scrape.HashFromTorrentURL(ctx, res.TorrentURL)
			if err != nil {
				slog.Info("no hash from .torrent link", "release", o.lead.Title, "err", err)
				return
			}
			res.InfoHash, res.Magnet = h, "magnet:?xt=urn:btih:"+h
		}(o.torrent)
	}
}

var errNotCached = errors.New("not cached (cache check)")

// cacheCheck is one account's answer to which torrents it has ready, asked
// for all of them at once. Only that account waits for it: the others and
// Usenet start at once.
type cacheCheck struct {
	name string
	bulk debrid.InstantAvailabilityBulkProvider
	done chan struct{}

	// Set before done is closed.
	known map[string]bool
	err   error
}

func checkCached(ctx context.Context, name string, bulk debrid.InstantAvailabilityBulkProvider, hashes []string) *cacheCheck {
	c := &cacheCheck{name: name, bulk: bulk, done: make(chan struct{})}
	go func() {
		defer close(c.done)
		if len(hashes) > 0 {
			c.known, c.err = c.ask(ctx, hashes)
		}
	}()
	return c
}

func (c *cacheCheck) ask(ctx context.Context, hashes []string) (map[string]bool, error) {
	known, err := c.bulk.CheckInstantAvailabilityBulk(ctx, hashes)
	if err != nil {
		slog.Warn("cache check failed", "provider", c.name, "err", err)
	}
	return lowerKeys(known), err
}

// allows reports whether the account may be tried for a torrent: it has it,
// or could not be asked. One whose hash came later is asked about by itself.
func (c *cacheCheck) allows(ctx context.Context, hash string) bool {
	if c == nil {
		return true
	}
	<-c.done
	if c.err != nil {
		return true
	}
	hash = strings.ToLower(hash)
	if has, asked := c.known[hash]; asked {
		return has
	}
	known, err := c.ask(ctx, []string{hash})
	return err != nil || known[hash]
}

// tryRelease tries one release on every source that has it at once (debrid
// accounts for the torrent, Usenet for the NZB) and takes the first that
// works. Late debrid winners have the torrent removed again.
func (r *Resolver) tryRelease(ctx context.Context, eligible []debrid.Provider, checks map[string]*cacheCheck, torrent scrape.Result, nzb *scrape.Result) (*Resolution, map[string]error) {
	if nzb == nil {
		return race(ctx, eligible, checks, torrent)
	}
	if len(eligible) == 0 {
		out, err := r.Usenet.Open(ctx, *nzb)
		if err != nil {
			return nil, map[string]error{"usenet": err}
		}
		return out, nil
	}
	type result struct {
		out  *Resolution
		errs map[string]error
	}
	tc, uc := make(chan result, 1), make(chan result, 1)
	dctx, stopDebrid := context.WithCancel(ctx) // stopped when Usenet is ready first
	defer stopDebrid()
	go func() { o, e := race(dctx, eligible, checks, torrent); tc <- result{o, e} }()
	go func() {
		o, err := r.Usenet.Open(ctx, *nzb)
		if err != nil {
			uc <- result{nil, map[string]error{"usenet": err}}
			return
		}
		uc <- result{o, nil}
	}()
	errs := map[string]error{}
	for pending := 2; pending > 0; pending-- {
		var got result
		var fromTorrent bool
		select {
		case got = <-tc:
			fromTorrent = true
		case got = <-uc:
		}
		for k, v := range got.errs {
			errs[k] = v
		}
		if got.out == nil {
			continue
		}
		if !fromTorrent && pending == 2 {
			// Usenet won: stop debrid, and drop its torrent if it came through.
			stopDebrid()
			go func() {
				if late := <-tc; late.out != nil {
					for _, p := range eligible {
						if p.Name() == late.out.Provider {
							remove(p, late.out)
						}
					}
				}
			}()
		}
		return got.out, errs
	}
	return nil, errs
}

// race tries one release on every eligible provider at once and returns
// whichever confirms it cached first; there is no preferred provider. A
// slower provider that also succeeds has the release removed again.
func race(ctx context.Context, providers []debrid.Provider, checks map[string]*cacheCheck, res scrape.Result) (*Resolution, map[string]error) {
	type outcome struct {
		p   debrid.Provider
		out *Resolution
		err error
	}
	errs := map[string]error{}
	if len(providers) == 0 {
		return nil, errs
	}
	// The others are stopped once one is ready: a slower account would go
	// through every step only to have its torrent removed again.
	ctx, stop := context.WithCancel(ctx)
	ch := make(chan outcome, len(providers))
	for _, p := range providers {
		go func(p debrid.Provider) {
			if !checks[p.Name()].allows(ctx, res.InfoHash) {
				ch <- outcome{p, nil, errNotCached}
				return
			}
			out, err := tryProvider(ctx, p, res)
			ch <- outcome{p, out, err}
		}(p)
	}
	var winner *Resolution
	pending := len(providers)
	for pending > 0 {
		o := <-ch
		pending--
		switch {
		case o.err != nil:
			errs[o.p.Name()] = o.err
		case winner == nil:
			winner = o.out
			stop()
			if pending > 0 {
				// Clean up after the others without making the viewer wait.
				go func(n int) {
					for ; n > 0; n-- {
						if late := <-ch; late.err == nil {
							remove(late.p, late.out)
						}
					}
				}(pending)
				return winner, errs
			}
		default:
			remove(o.p, o.out)
		}
	}
	stop()
	return winner, errs
}

// tryProvider adds the release, keeps only its main video file, and returns
// a direct link if the provider has it cached. Uncached torrents are removed
// again so nothing is left downloading on the account, except ones that
// were on it before.
func tryProvider(ctx context.Context, p debrid.Provider, res scrape.Result) (*Resolution, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	started := time.Now()
	added, err := p.AddMagnet(ctx, res.Magnet)
	if err != nil {
		return nil, fmt.Errorf("add: %w", err)
	}
	// ours: the add made a new entry rather than finding the owner's.
	reuser, reuses := p.(debrid.Reuser)
	keep, ours := false, !reuses
	defer func() {
		if !keep && ours {
			removeTorrent(p, added.ID)
		}
	}()
	info, err := p.GetTorrentInfo(ctx, added.ID)
	if err != nil {
		return nil, fmt.Errorf("info: %w", err)
	}
	if reuses {
		ours = !reuser.WasThere(info, started)
	}
	idx := mainVideo(info.Files, res.FileIdx, res.Season, res.Episode, res.Absolute)
	if idx < 0 {
		return nil, errors.New("no video file")
	}
	file := info.Files[idx]
	if _, auto := p.(debrid.AutoSelect); !auto {
		if err := p.SelectFiles(ctx, added.ID, strconv.Itoa(file.ID)); err != nil {
			return nil, fmt.Errorf("select: %w", err)
		}
		if info, err = p.GetTorrentInfo(ctx, added.ID); err != nil { // now with the link
			return nil, fmt.Errorf("info: %w", err)
		}
	}
	if strings.ToLower(info.Status) != "downloaded" {
		return nil, fmt.Errorf("not cached (status %s)", info.Status)
	}
	link := ""
	if p.Name() == "torbox" {
		// TorBox lists one link per file, in file order.
		for i, f := range info.Files {
			if f.ID == file.ID && i < len(info.Links) {
				link = info.Links[i]
			}
		}
	} else if len(info.Links) > 0 {
		link = info.Links[0] // only the one file is selected
	}
	if link == "" {
		return nil, errors.New("no link for the video file")
	}
	un, err := p.UnrestrictLink(ctx, link)
	if err != nil {
		return nil, fmt.Errorf("unrestrict: %w", err)
	}
	keep = true
	name := un.Filename
	if name == "" {
		name = path.Base(file.Path)
	}
	size := un.Filesize
	if size == 0 {
		size = file.Bytes // TorBox's requestdl does not report a size
	}
	return &Resolution{URL: un.DownloadURL, Filename: name, Size: size, Provider: p.Name(), TorrentID: added.ID, added: ours}, nil
}

// remove takes a torrent this server added off the account again. One the
// account already had is never touched: another program may be using it.
func remove(p debrid.Provider, res *Resolution) {
	if res.added {
		removeTorrent(p, res.TorrentID)
	}
}

func removeTorrent(p debrid.Provider, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := p.DeleteTorrent(ctx, id); err != nil {
		slog.Warn("a torrent that was not used is still on the account", "provider", p.Name(), "torrent", id, "err", err)
	}
}

// mainVideo picks the file Torrentio pointed at (fileIdx) when it is a video,
// else the largest video. For an episode (season > 0) inside a pack, fileIdx
// is only trusted when that file's name is the episode; otherwise the file
// named for the episode is used, and -1 when no file is.
func mainVideo(files []debrid.File, fileIdx *int, season, episode, absolute int) int {
	is := func(name string) bool {
		return epmatch.Is(name, season, episode) || (absolute > 0 && epmatch.IsAbsolute(name, absolute))
	}
	var videos []int
	for i, f := range files {
		if epmatch.IsVideo(f.Path) && !strings.Contains(strings.ToLower(f.Path), "sample") {
			videos = append(videos, i)
		}
	}
	if len(videos) == 0 {
		return -1
	}
	if season > 0 && len(videos) > 1 {
		if fileIdx != nil && *fileIdx >= 0 && *fileIdx < len(files) && is(files[*fileIdx].Path) {
			return *fileIdx
		}
		var named []int
		for _, i := range videos {
			if is(files[i].Path) {
				named = append(named, i)
			}
		}
		if len(named) == 0 {
			return -1
		}
		videos = named
	}
	if fileIdx != nil {
		for _, i := range videos {
			if i == *fileIdx {
				return i
			}
		}
	}
	sort.Slice(videos, func(a, b int) bool { return files[videos[a]].Bytes > files[videos[b]].Bytes })
	return videos[0]
}

func lowerKeys(m map[string]bool) map[string]bool {
	out := make(map[string]bool, len(m))
	for k, v := range m {
		out[strings.ToLower(k)] = v
	}
	return out
}

// blockedFor is how long a ban is believed before the account is asked again.
const blockedFor = 24 * time.Hour

// blockList remembers torrents an account said it has banned, so that the next
// title that finds them does not wait for the same answer.
type blockList struct {
	mu sync.Mutex
	at map[string]time.Time // "provider|hash"
}

func (b *blockList) add(provider, hash string) {
	if hash == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.at == nil {
		b.at = map[string]time.Time{}
	}
	for k, t := range b.at {
		if time.Since(t) > blockedFor {
			delete(b.at, k)
		}
	}
	b.at[provider+"|"+strings.ToLower(hash)] = time.Now()
}

func (b *blockList) has(provider, hash string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	t, ok := b.at[provider+"|"+strings.ToLower(hash)]
	return ok && time.Since(t) <= blockedFor
}
