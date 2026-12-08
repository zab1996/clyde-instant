package scrape

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/redact"
)

// torrentHTTP does not follow redirects: an indexer may answer a .torrent
// link with a redirect to a magnet, which holds the hash.
var torrentHTTP = &http.Client{Timeout: 20 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme == "magnet" {
			return http.ErrUseLastResponse
		}
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		return nil
	}}

// HashFromTorrentURL gets a release's info hash from its .torrent link:
// the magnet it redirects to, or the SHA-1 of the torrent's info dictionary.
func HashFromTorrentURL(ctx context.Context, link string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := torrentHTTP.Do(req)
	if err != nil {
		if h := hashFromMagnet(err.Error()); h != "" { // magnet in a redirect error
			return h, nil
		}
		return "", redact.Err(err)
	}
	defer resp.Body.Close()
	if loc := resp.Header.Get("Location"); strings.HasPrefix(strings.ToLower(loc), "magnet:") {
		if h := hashFromMagnet(loc); h != "" {
			return h, nil
		}
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("torrent link: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return "", err
	}
	if h := hashFromMagnet(string(body)); h != "" && !bytes.HasPrefix(body, []byte("d")) {
		return h, nil
	}
	return InfoHash(body)
}

// InfoHash is the SHA-1 of a .torrent's bencoded info dictionary.
func InfoHash(torrent []byte) (string, error) {
	if len(torrent) == 0 || torrent[0] != 'd' {
		return "", errors.New("not a torrent file")
	}
	i := 1
	for i < len(torrent) && torrent[i] != 'e' {
		key, next, err := bstring(torrent, i)
		if err != nil {
			return "", err
		}
		end, err := bskip(torrent, next, 0)
		if err != nil {
			return "", err
		}
		if key == "info" {
			sum := sha1.Sum(torrent[next:end])
			return hex.EncodeToString(sum[:]), nil
		}
		i = end
	}
	return "", errors.New("torrent has no info dictionary")
}

// bstring reads "<len>:<bytes>" at i.
func bstring(b []byte, i int) (string, int, error) {
	colon := bytes.IndexByte(b[i:], ':')
	if colon < 0 {
		return "", 0, errors.New("bad torrent string")
	}
	n, err := strconv.Atoi(string(b[i : i+colon]))
	start := i + colon + 1
	if err != nil || n < 0 || start+n > len(b) {
		return "", 0, errors.New("bad torrent string")
	}
	return string(b[start : start+n]), start + n, nil
}

// bskip returns the index after the bencoded value at i.
func bskip(b []byte, i, depth int) (int, error) {
	if i >= len(b) || depth > 64 {
		return 0, errors.New("truncated torrent")
	}
	switch c := b[i]; {
	case c == 'i':
		e := bytes.IndexByte(b[i:], 'e')
		if e < 0 {
			return 0, errors.New("bad torrent integer")
		}
		return i + e + 1, nil
	case c == 'l' || c == 'd':
		i++
		for i < len(b) && b[i] != 'e' {
			var err error
			if i, err = bskip(b, i, depth+1); err != nil {
				return 0, err
			}
		}
		if i >= len(b) {
			return 0, errors.New("truncated torrent")
		}
		return i + 1, nil
	case c >= '0' && c <= '9':
		_, next, err := bstring(b, i)
		return next, err
	}
	return 0, errors.New("bad torrent value")
}
