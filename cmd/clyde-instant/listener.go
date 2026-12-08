package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// listener serves the handler on one address and can move to another
// without a restart: it binds the new address first, then closes the old.
type listener struct {
	handler http.Handler
	tls     *tls.Config // when set, secure connections share the port

	mu   sync.Mutex
	srv  *http.Server
	addr string
}

func (l *listener) Serve(addr string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.srv != nil && addr == l.addr {
		return nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	if l.tls != nil {
		ln = sniff(ln, l.tls)
	}
	// No write timeout: a film streams for hours.
	srv := &http.Server{Handler: l.handler, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("http server stopped", "addr", addr, "err", err)
		}
	}()
	if old := l.srv; old != nil {
		slog.Info("moved to a new listen address", "from", l.addr, "to", addr)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if old.Shutdown(ctx) != nil {
				_ = old.Close()
			}
		}()
	}
	l.srv, l.addr = srv, addr
	return nil
}

// Close stops serving. Open streams get a few seconds to finish, then are
// cut: a player holding a range read would otherwise block forever.
func (l *listener) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if l.srv.Shutdown(ctx) != nil {
			_ = l.srv.Close()
		}
	}
}

// --- addresses ---------------------------------------------------------------

// defaultPublish is what clients are told to connect to: the LAN address
// (when listening on all interfaces) and loopback, on the listen port.
func defaultPublish(listen string) []string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return nil
	}
	var out []string
	if host == "" || host == "0.0.0.0" || host == "::" {
		if ip := lanIP(); ip != "" {
			out = append(out, "http://"+net.JoinHostPort(ip, port))
		}
		host = "127.0.0.1"
	}
	return append(out, "http://"+net.JoinHostPort(host, port))
}

// lanIP is this machine's address on the network that holds the default
// route. Connecting a UDP socket sends nothing; it only picks the route.
// Falls back to any private IPv4 address that is not a container bridge.
func lanIP() string {
	if c, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		defer c.Close()
		if a, ok := c.LocalAddr().(*net.UDPAddr); ok && a.IP.IsPrivate() {
			return a.IP.String()
		}
	}
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || strings.HasPrefix(ifc.Name, "docker") ||
			strings.HasPrefix(ifc.Name, "br-") || strings.HasPrefix(ifc.Name, "veth") {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
				return n.IP.String()
			}
		}
	}
	return ""
}

func listenPort(listen string) int {
	if _, p, err := net.SplitHostPort(listen); err == nil {
		if n, err := strconv.Atoi(p); err == nil {
			return n
		}
	}
	return 32400
}

func hostOrLocal(listen string) string {
	host, _, _ := net.SplitHostPort(listen)
	if host == "" || host == "0.0.0.0" || host == "::" {
		return "127.0.0.1"
	}
	return host
}
