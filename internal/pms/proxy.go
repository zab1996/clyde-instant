package pms

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/zab1996/clyde-instant/internal/redact"
)

// upstream streams from debrid CDNs: no overall timeout (a film takes
// hours), but bounded connection and header waits.
var upstream = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	TLSHandshakeTimeout:   15 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
	MaxIdleConnsPerHost:   8,
}}

// errUpstream is a failure of the remote file before anything was sent to
// the client, so the request can still be retried elsewhere.
type errUpstream struct {
	status int // 0 when the request itself failed
	err    error
}

func (e *errUpstream) Error() string {
	if e.status != 0 {
		return fmt.Sprintf("upstream answered HTTP %d %s", e.status, http.StatusText(e.status))
	}
	return "upstream unavailable: " + e.err.Error()
}

// proxyRange forwards a client's (range) request to a remote file and
// streams the answer back, so Plex clients direct-play debrid links. A
// failure before the answer starts is returned unwritten, for failover.
func proxyRange(w http.ResponseWriter, r *http.Request, url string) error {
	req, err := http.NewRequestWithContext(r.Context(), r.Method, url, nil)
	if err != nil {
		return &errUpstream{err: err}
	}
	for _, h := range []string{"Range", "If-Range"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	resp, err := upstream.Do(req)
	if err != nil {
		return &errUpstream{err: redact.Err(err)} // the link plays for anyone
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		return &errUpstream{status: resp.StatusCode}
	}
	for _, h := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Last-Modified", "ETag"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	if w.Header().Get("Accept-Ranges") == "" {
		w.Header().Set("Accept-Ranges", "bytes")
	}
	w.WriteHeader(resp.StatusCode)
	if r.Method != http.MethodHead {
		// A break now cannot be retried: the client asks for the rest itself.
		_, _ = io.Copy(w, resp.Body)
	}
	return nil
}
