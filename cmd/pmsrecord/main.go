// Command pmsrecord is a logging reverse proxy for a real Plex Media Server.
// It records every request/response pair a Plex client makes so Clyde Instant's PMS
// layer can be checked against real traffic. Tokens are redacted before
// anything is written; media bodies are not stored.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const maxBody = 512 << 10

var tokenPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(X-Plex-Token=)[^&"\s]+`),
	regexp.MustCompile(`(?i)((?:accessToken|authToken|authenticationToken|token)=")[^"]*`),
	regexp.MustCompile(`(?i)("(?:accessToken|authToken|authenticationToken|token)"\s*:\s*")[^"]*`),
	regexp.MustCompile(`(?i)((?:publicAddress|address|host)="?)(\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3})`),
	regexp.MustCompile(`(?i)("(?:publicAddress|address|host)"\s*:\s*")(\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3})`),
	regexp.MustCompile(`()[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`),
}

// seenTokens holds every token value observed in a request so it can be
// scrubbed wherever it reappears, whatever attribute name carries it.
var seenTokens sync.Map

func rememberToken(t string) {
	if len(t) >= 8 {
		seenTokens.Store(t, struct{}{})
	}
}

func redact(s string) string {
	for _, re := range tokenPatterns {
		s = re.ReplaceAllString(s, "${1}REDACTED")
	}
	seenTokens.Range(func(k, _ any) bool {
		s = strings.ReplaceAll(s, k.(string), "REDACTED")
		return true
	})
	return s
}

func isSecretHeader(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "token") || n == "authorization" || n == "cookie" || n == "set-cookie"
}

type exchange struct {
	Time     time.Time         `json:"time"`
	Method   string            `json:"method"`
	URL      string            `json:"url"`
	ReqHdr   map[string]string `json:"request_headers"`
	ReqBody  string            `json:"request_body,omitempty"`
	Status   int               `json:"status"`
	RespHdr  map[string]string `json:"response_headers"`
	RespBody string            `json:"response_body,omitempty"`
	Skipped  string            `json:"body_skipped,omitempty"`
	Millis   int64             `json:"ms"`
}

type ctxKey struct{}

func contextWith(r *http.Request, e *exchange) context.Context {
	return context.WithValue(r.Context(), ctxKey{}, e)
}

func flatten(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		if isSecretHeader(k) {
			out[k] = "REDACTED"
			continue
		}
		out[k] = redact(strings.Join(v, ", "))
	}
	return out
}

func isText(contentType string) bool {
	ct := strings.ToLower(contentType)
	return strings.Contains(ct, "xml") || strings.Contains(ct, "json") ||
		strings.HasPrefix(ct, "text/") || strings.Contains(ct, "mpegurl") || strings.Contains(ct, "dash")
}

type capturingBody struct {
	io.ReadCloser
	buf   bytes.Buffer
	keep  bool
	done  func(body string, truncated bool)
	once  sync.Once
	total int
}

func (c *capturingBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.total += n
	if c.keep && c.buf.Len() < maxBody {
		room := maxBody - c.buf.Len()
		if n < room {
			room = n
		}
		c.buf.Write(p[:room])
	}
	if err == io.EOF {
		c.finish()
	}
	return n, err
}

func (c *capturingBody) Close() error {
	c.finish()
	return c.ReadCloser.Close()
}

func (c *capturingBody) finish() {
	c.once.Do(func() { c.done(c.buf.String(), c.total > c.buf.Len()) })
}

func main() {
	listen := flag.String("listen", "127.0.0.1:32491", "address to listen on")
	target := flag.String("target", "http://127.0.0.1:32490", "real PMS base URL")
	out := flag.String("out", "testdata/pms/sessions", "directory for JSONL session files")
	har := flag.String("har", "", "convert a browser HAR export instead of proxying")
	flag.Parse()

	if *har != "" {
		path, n, err := importHAR(*har, *out)
		if err != nil {
			log.Fatal(err)
		}
		log.Printf("wrote %d PMS exchanges to %s", n, path)
		return
	}

	upstream, err := url.Parse(*target)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	path := filepath.Join(*out, time.Now().UTC().Format("20060102T150405Z")+".jsonl")
	f, err := os.Create(path)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	var mu sync.Mutex
	enc := json.NewEncoder(f)
	write := func(e *exchange) {
		mu.Lock()
		defer mu.Unlock()
		if err := enc.Encode(e); err != nil {
			log.Printf("write: %v", err)
		}
	}

	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.ModifyResponse = func(resp *http.Response) error {
		e := resp.Request.Context().Value(ctxKey{}).(*exchange)
		e.Status = resp.StatusCode
		e.RespHdr = flatten(resp.Header)
		keep := isText(resp.Header.Get("Content-Type"))
		if !keep {
			e.Skipped = "binary " + resp.Header.Get("Content-Type")
		}
		resp.Body = &capturingBody{ReadCloser: resp.Body, keep: keep, done: func(body string, truncated bool) {
			e.RespBody = redact(body)
			if truncated && keep {
				e.Skipped = "truncated at 512KiB"
			}
			e.Millis = time.Since(e.Time).Milliseconds()
			write(e)
		}}
		return nil
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rememberToken(r.Header.Get("X-Plex-Token"))
		rememberToken(r.URL.Query().Get("X-Plex-Token"))
		e := &exchange{Time: time.Now(), Method: r.Method, URL: redact(r.URL.RequestURI()), ReqHdr: flatten(r.Header)}
		if r.Body != nil && r.ContentLength > 0 && r.ContentLength < maxBody {
			b, _ := io.ReadAll(r.Body)
			e.ReqBody = redact(string(b))
			r.Body = io.NopCloser(bytes.NewReader(b))
		}
		r = r.WithContext(contextWith(r, e))
		proxy.ServeHTTP(w, r)
	})

	log.Printf("recording %s -> %s into %s", *listen, *target, path)
	log.Fatal(http.ListenAndServe(*listen, handler))
}
