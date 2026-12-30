package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	stdimage "image"
	"image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	_ "golang.org/x/image/webp"

	"github.com/zab1996/clyde-instant/internal/budget"
	"github.com/zab1996/clyde-instant/internal/catalog"
)

const (
	posterTimeout  = 6 * time.Second // then the plain poster is shown
	posterPause    = 5 * time.Minute // how long a failing service is left alone
	posterFails    = 3               // failures in a row that make it failing: one title may just be broken
	posterMaxSide  = 4000
	posterMaxBytes = 10 << 20
)

// errNoPoster: the service answered, but has no poster for the title.
var errNoPoster = errors.New("no poster")

// posterClient does not follow redirects: services redirect to a plain poster
// elsewhere when they have none, and TMDB's is better.
var posterClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

var posterSlots = make(chan struct{}, 8)

func posterDay() int64 { return time.Now().Unix() / 86400 }

// posterStamp changes with the poster service, and daily while there is one
// (tags such as Trending come and go) and when it is back after failing, or
// apps would keep the plain posters shown meanwhile. 0 without one.
func (od *onDemand) posterStamp() int64 {
	pattern := od.cfg.Get().PosterURL
	if pattern == "" {
		return 0
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(pattern))
	stamp := int64(h.Sum32()) + posterDay()
	if until := od.posterPause.Load(); until <= time.Now().Unix() {
		stamp += until
	}
	return stamp
}

// posterAddress fills in pattern for a movie, or a show's poster holder.
// "" when the title lacks an id the pattern needs, and for episode stills
// and season posters.
func posterAddress(pattern string, m *catalog.Movie) string {
	if pattern == "" || m.TMDBID == 0 || m.Number > 0 {
		return ""
	}
	if strings.Contains(pattern, "{imdb_id}") && m.IMDbID == "" {
		return ""
	}
	kind := "movie"
	if m.Show != nil {
		kind = "series"
	}
	return strings.NewReplacer("{imdb_id}", url.PathEscape(m.IMDbID), "{tmdb_id}", strconv.Itoa(m.TMDBID), "{type}", kind).Replace(pattern)
}

// servicePoster is the title's poster from the poster service in the
// settings, as JPEG. false: show TMDB's.
func (od *onDemand) servicePoster(ctx context.Context, m *catalog.Movie) ([]byte, bool) {
	addr := posterAddress(od.cfg.Get().PosterURL, m)
	if addr == "" {
		return nil, false
	}
	key := fmt.Sprintf("poster %d %s", posterDay(), addr)
	if img, ok := od.imageCache.Get(key); ok {
		return img.data, len(img.data) > 0
	}
	if od.imageDisk != nil {
		if data, ok := od.imageDisk.Get(key); ok {
			od.imageCache.Put(key, image{data, "image/jpeg"}, int64(len(data)))
			return data, true
		}
	}
	// A few at a time, each with its own timeout once it is its turn: a big
	// library asks for hundreds at once.
	select {
	case posterSlots <- struct{}{}:
		defer func() { <-posterSlots }()
	case <-ctx.Done():
		return nil, false
	}
	if time.Now().Unix() < od.posterPause.Load() {
		return nil, false
	}
	fctx, cancel := context.WithTimeout(ctx, posterTimeout)
	defer cancel()
	data, err := fetchPoster(fctx, addr)
	switch {
	case errors.Is(err, errNoPoster):
		od.imageCache.Put(key, image{}, 1) // not asked again today
		return nil, false
	case errors.Is(err, budget.ErrLimited):
		return nil, false
	case err != nil:
		if ctx.Err() == nil && od.posterFailed.Add(1) >= posterFails { // not just an app that scrolled on
			od.posterFailed.Store(0)
			od.posterPause.Store(time.Now().Add(posterPause).Unix())
			slog.Warn("poster service failed; plain posters for 5 minutes", "err", err)
		}
		return nil, false
	}
	od.posterFailed.Store(0)
	od.imageCache.Put(key, image{data, "image/jpeg"}, int64(len(data)))
	if od.imageDisk != nil {
		od.imageDisk.Put(key, data)
	}
	return data, true
}

// fetchPoster downloads a poster. WebP and PNG become JPEG, which every Plex
// app draws.
func fetchPoster(ctx context.Context, addr string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		return nil, errors.New("bad address")
	}
	resp, err := posterClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the address, which may hold a key
		}
		return nil, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound, resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, errNoPoster
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, posterMaxBytes))
	if err != nil {
		return nil, err
	}
	c, format, err := stdimage.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("not a picture: %w", err)
	}
	if c.Width > posterMaxSide || c.Height > posterMaxSide {
		return nil, fmt.Errorf("picture too large: %dx%d", c.Width, c.Height)
	}
	if format == "jpeg" {
		return data, nil
	}
	img, _, err := stdimage.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 90}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
