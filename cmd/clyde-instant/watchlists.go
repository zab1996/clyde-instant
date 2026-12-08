package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/library"
	"github.com/zab1996/clyde-instant/internal/sources"
)

// watchlistTTL is how long a viewer's watchlist is reused: library rows are
// opened often and must not each ask plex.tv.
const watchlistTTL = 10 * time.Minute

// watchlists reads each viewer's own Plex watchlist with the token their
// app sends, for the "Your Watchlist" rows in Movies and TV Shows.
type watchlists struct {
	lib      func() *library.Library
	clientID string

	mu      sync.Mutex
	byToken map[string]*viewerList // key: token hash
}

type viewerList struct {
	mu            sync.Mutex
	src           *sources.PlexWatchlist
	movies, shows []int
	at            time.Time
}

func newWatchlists(lib func() *library.Library, clientID string) *watchlists {
	return &watchlists{lib: lib, clientID: clientID, byToken: map[string]*viewerList{}}
}

func tokenKey(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:8])
}

// For returns the viewer's watchlist movies and shows (TMDB details from
// the library's cache).
func (w *watchlists) For(ctx context.Context, token string) ([]*catalog.Movie, []*catalog.Show) {
	lib := w.lib()
	if lib == nil || token == "" {
		return nil, nil
	}
	k := tokenKey(token)
	w.mu.Lock()
	vl := w.byToken[k]
	if vl == nil {
		vl = &viewerList{src: sources.NewPlexWatchlist(token, w.clientID)}
		w.byToken[k] = vl
	}
	w.mu.Unlock()

	vl.mu.Lock()
	if time.Since(vl.at) > watchlistTTL {
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		movies, shows, err := vl.src.Items(fctx)
		cancel()
		if err != nil {
			slog.Warn("watchlist", "err", err)
		} else {
			vl.movies, vl.shows = movies, shows
		}
		vl.at = time.Now() // a failure is not retried on every row either
	}
	movieIDs, showIDs := vl.movies, vl.shows
	vl.mu.Unlock()

	movies := lib.Movies(ctx, movieIDs)
	var shows []*catalog.Show
	for _, id := range showIDs {
		if sh := lib.Show(ctx, id); sh != nil {
			shows = append(shows, sh)
		}
	}
	return movies, shows
}
