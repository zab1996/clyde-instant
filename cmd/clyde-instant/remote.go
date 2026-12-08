package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/fsutil"
	"github.com/zab1996/clyde-instant/internal/plextv"
)

// Remote access as Plex Media Server does it. plex.tv issues this server a
// certificate for *.<hash>.plex.direct, and Plex apps connect securely to
// 1-2-3-4.<hash>.plex.direct:port, which resolves to 1.2.3.4. Secure and
// plain connections share the listen port. With a remote port set, the
// public address plex.tv sees is published with it.

// remote keeps the certificate and the public address.
type remote struct {
	dir   string // data folder
	tv    *plextv.Client
	token func() string

	mu      sync.Mutex
	cert    *tls.Certificate
	expires time.Time
	issued  time.Time
	retryAt time.Time
	ip      string // public address, as plex.tv last saw it
	ipAt    time.Time
}

const (
	certFile = "plexdirect.crt"
	keyFile  = "plexdirect.key"
	ipEvery  = 10 * time.Minute
)

func newRemote(dir string, tv *plextv.Client, token func() string) *remote {
	r := &remote{dir: dir, tv: tv, token: token}
	if err := r.load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("plex.direct certificate", "err", err)
	}
	return r
}

func (r *remote) load() error {
	c, err := tls.LoadX509KeyPair(filepath.Join(r.dir, certFile), filepath.Join(r.dir, keyFile))
	if err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.cert, r.expires, r.issued = &c, leaf.NotAfter, leaf.NotBefore
	r.mu.Unlock()
	return nil
}

// secure reports whether a usable certificate is installed.
func (r *remote) secure() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cert != nil && time.Now().Before(r.expires)
}

func (r *remote) tlsConfig() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.cert == nil {
			return nil, errors.New("no plex.direct certificate yet")
		}
		return r.cert, nil
	}}
}

// due reports whether to ask for a certificate now: none, or a third of its
// life (at least a week) left, and plex.tv has not asked us to wait.
func (r *remote) due(now time.Time) (bool, string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.Before(r.retryAt) {
		return false, "", 0
	}
	if r.cert == nil {
		return true, "missing", 0
	}
	before := max(r.expires.Sub(r.issued)/3, 7*24*time.Hour)
	if now.After(r.expires.Add(-before)) {
		return true, "expiring", int(max(r.expires.Sub(now), 0) / time.Second)
	}
	return false, "", 0
}

// keepCertificate gets the certificate and renews it, checking every six
// hours. republish is told when one is installed.
func (r *remote) keepCertificate(ctx context.Context, republish chan<- struct{}) {
	for {
		if ok, reason, left := r.due(time.Now()); ok && r.token() != "" {
			slog.Info("asking plex.tv for the plex.direct certificate", "reason", reason)
			rctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
			certPEM, keyPEM, subj, err := r.tv.RequestCert(rctx, r.token(), reason, left)
			cancel()
			if err == nil {
				err = r.save(certPEM, keyPEM)
			}
			r.mu.Lock()
			switch {
			case err == nil:
				r.retryAt = time.Time{}
			case errors.Is(err, plextv.ErrRateLimited):
				r.retryAt = time.Now().Add(6 * time.Hour)
			default:
				r.retryAt = time.Now().Add(time.Hour)
			}
			r.mu.Unlock()
			if err != nil {
				slog.Warn("plex.direct certificate not issued", "err", err)
			} else {
				slog.Info("plex.direct certificate installed", "name", subj.CommonName, "expires", r.expires.Format("2006-01-02"))
				select {
				case republish <- struct{}{}:
				default:
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(6 * time.Hour):
		}
	}
}

func (r *remote) save(certPEM, keyPEM []byte) error {
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return err
	}
	if err := fsutil.WriteFile(filepath.Join(r.dir, keyFile), keyPEM, 0o600); err != nil {
		return err
	}
	if err := fsutil.WriteFile(filepath.Join(r.dir, certFile), certPEM, 0o644); err != nil {
		return err
	}
	return r.load()
}

// publicURL is the remote address to publish ("" when off or unknown); the
// public IP is asked of plex.tv at most every ipEvery.
func (r *remote) publicURL(ctx context.Context, port int) string {
	if port <= 0 {
		return ""
	}
	r.mu.Lock()
	ip, at := r.ip, r.ipAt
	r.mu.Unlock()
	if time.Since(at) >= ipEvery {
		qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		got, err := r.tv.PublicIP(qctx)
		cancel()
		r.mu.Lock()
		r.ipAt = time.Now()
		if err == nil {
			if got != r.ip && r.ip != "" {
				slog.Info("public address changed")
			}
			r.ip = got
		} else {
			slog.Warn("public address unknown", "err", err)
		}
		ip = r.ip
		r.mu.Unlock()
	}
	if ip == "" || strings.Contains(ip, ":") { // plex.direct names are IPv4
		return ""
	}
	return "http://" + net.JoinHostPort(ip, strconv.Itoa(port))
}

// --- one port for secure and plain connections ---------------------------

// sniffing hands out each accepted connection as TLS when its first byte
// opens a TLS handshake (0x16), else as it is, as PMS serves both on one
// port. The first byte is waited for off the accept loop.
type sniffing struct {
	net.Listener
	cfg   *tls.Config
	conns chan net.Conn
	errc  chan error
	done  chan struct{}
	once  sync.Once
}

func sniff(ln net.Listener, cfg *tls.Config) net.Listener {
	s := &sniffing{Listener: ln, cfg: cfg, conns: make(chan net.Conn), errc: make(chan error, 1), done: make(chan struct{})}
	go s.loop()
	return s
}

func (s *sniffing) loop() {
	for {
		c, err := s.Listener.Accept()
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			s.errc <- err
			return
		}
		go s.classify(c)
	}
}

func (s *sniffing) classify(c net.Conn) {
	_ = c.SetReadDeadline(time.Now().Add(15 * time.Second))
	br := bufio.NewReader(c)
	b, err := br.Peek(1)
	_ = c.SetReadDeadline(time.Time{})
	if err != nil {
		c.Close()
		return
	}
	var out net.Conn = &peeked{Conn: c, r: br}
	if b[0] == 0x16 {
		out = tls.Server(out, s.cfg)
	}
	select {
	case s.conns <- out:
	case <-s.done:
		c.Close()
	}
}

func (s *sniffing) Accept() (net.Conn, error) {
	select {
	case c := <-s.conns:
		return c, nil
	case err := <-s.errc:
		return nil, err
	case <-s.done:
		return nil, net.ErrClosed
	}
}

func (s *sniffing) Close() error {
	s.once.Do(func() { close(s.done) })
	return s.Listener.Close()
}

// peeked is a connection whose first bytes were read ahead.
type peeked struct {
	net.Conn
	r *bufio.Reader
}

func (p *peeked) Read(b []byte) (int, error) { return p.r.Read(b) }
