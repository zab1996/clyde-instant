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
	"github.com/zab1996/clyde-instant/internal/scrape"
)

// Trying a release: on every account that may have it and on Usenet at once.

// tryRelease tries one release on every source that has it at once (debrid
// accounts for the torrent, Usenet for the NZB) and takes the first that
// works. Late debrid winners have the torrent removed again.
func (r *Resolver) tryRelease(ctx context.Context, eligible []debrid.Provider, torrent scrape.Result, nzb *scrape.Result) (*Resolution, map[string]error) {
	if nzb == nil {
		return race(ctx, eligible, torrent)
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
	go func() { o, e := race(ctx, eligible, torrent); tc <- result{o, e} }()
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
			// Usenet won: drop the debrid torrent if it also comes through.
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
func race(ctx context.Context, providers []debrid.Provider, res scrape.Result) (*Resolution, map[string]error) {
	type outcome struct {
		p   debrid.Provider
		out *Resolution
		err error
	}
	errs := map[string]error{}
	if len(providers) == 0 {
		return nil, errs
	}
	ch := make(chan outcome, len(providers))
	for _, p := range providers {
		go func(p debrid.Provider) {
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
	if err := p.SelectFiles(ctx, added.ID, strconv.Itoa(file.ID)); err != nil {
		return nil, fmt.Errorf("select: %w", err)
	}
	info, err = p.GetTorrentInfo(ctx, added.ID)
	if err != nil {
		return nil, fmt.Errorf("info: %w", err)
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
