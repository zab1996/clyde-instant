package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

func selfSigned(t *testing.T, notBefore, notAfter time.Time) (certPEM, keyPEM []byte) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "*.abc.plex.direct"},
		DNSNames: []string{"*.abc.plex.direct"}, NotBefore: notBefore, NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, _ := x509.MarshalECPrivateKey(key)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})
}

// Secure and plain connections share one port, as on a Plex server.
func TestOnePortServesTLSAndPlain(t *testing.T) {
	r := &remote{dir: t.TempDir()}
	c, k := selfSigned(t, time.Now().Add(-time.Hour), time.Now().Add(90*24*time.Hour))
	if err := r.save(c, k); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sl := sniff(ln, r.tlsConfig())
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.TLS != nil {
			io.WriteString(w, "secure")
		} else {
			io.WriteString(w, "plain")
		}
	})}
	go srv.Serve(sl)
	defer srv.Close()
	addr := ln.Addr().String()
	get := func(c *http.Client, url string) string {
		resp, err := c.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if got := get(http.DefaultClient, "http://"+addr+"/"); got != "plain" {
		t.Errorf("http: %q", got)
	}
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	if got := get(insecure, "https://"+addr+"/"); got != "secure" {
		t.Errorf("https: %q", got)
	}
	// A client that connects and says nothing does not hold up the others.
	idle, _ := net.Dial("tcp", addr)
	defer idle.Close()
	if got := get(http.DefaultClient, "http://"+addr+"/"); got != "plain" {
		t.Errorf("http after an idle connection: %q", got)
	}
}

func TestCertificateRenewal(t *testing.T) {
	now := time.Now()
	r := &remote{dir: t.TempDir()}
	if ok, reason, _ := r.due(now); !ok || reason != "missing" {
		t.Errorf("no certificate: due=%v %q", ok, reason)
	}
	c, k := selfSigned(t, now.Add(-10*24*time.Hour), now.Add(80*24*time.Hour)) // 90 days, 80 left
	if err := r.save(c, k); err != nil {
		t.Fatal(err)
	}
	if ok, _, _ := r.due(now); ok {
		t.Error("a fresh certificate is not renewed")
	}
	if ok, reason, left := r.due(now.Add(60 * 24 * time.Hour)); !ok || reason != "expiring" || left <= 0 {
		t.Errorf("20 of 90 days left: due=%v %q %d", ok, reason, left)
	}
	r.retryAt = now.Add(61 * 24 * time.Hour)
	if ok, _, _ := r.due(now.Add(60 * 24 * time.Hour)); ok {
		t.Error("plex.tv asked to wait")
	}
	if !r.secure() {
		t.Error("an installed certificate is secure")
	}
	if _, err := filepath.Glob(filepath.Join(r.dir, "*")); err != nil {
		t.Fatal(err)
	}
}
