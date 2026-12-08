package plextv

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Remote access, as a Plex Media Server does it: plex.tv says what public
// address it sees, and issues a certificate for *.<hash>.plex.direct, the
// names Plex apps use for secure connections (1-2-3-4.<hash>.plex.direct
// resolves to 1.2.3.4).


// ErrRateLimited: plex.tv limits certificate requests per server.
var ErrRateLimited = errors.New("plex.tv: too many certificate requests; try later")

// PublicIP is this network's public address as plex.tv sees it.
func (c *Client) PublicIP(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+"/:/ip", nil)
	if err != nil {
		return "", err
	}
	c.headers(req)
	resp, err := c.do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	ip := net.ParseIP(strings.TrimSpace(string(b)))
	if resp.StatusCode != http.StatusOK || ip == nil {
		return "", fmt.Errorf("plex.tv public address: HTTP %d", resp.StatusCode)
	}
	return ip.String(), nil
}

// CertSubject is the certificate name plex.tv assigned this server.
type CertSubject struct {
	CommonName string // *.<hash>.plex.direct
	Hash       string
	raw        []byte // the subject as DER, put in the request verbatim
}

func (c *Client) CertSubject(ctx context.Context, serverToken string) (CertSubject, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		apiBase+"/api/v2/devices/"+url.PathEscape(c.MachineID)+"/certificate/subject", nil)
	if err != nil {
		return CertSubject{}, err
	}
	c.headers(req)
	req.Header.Set("X-Plex-Token", serverToken)
	req.Header.Set("Accept", "application/xml")
	resp, err := c.do(req)
	if err != nil {
		return CertSubject{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return CertSubject{}, fmt.Errorf("plex.tv certificate subject: HTTP %d", resp.StatusCode)
	}
	var x struct {
		CommonName string `xml:"commonName,attr"`
		Subject    string `xml:"subject,attr"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&x); err != nil {
		return CertSubject{}, fmt.Errorf("plex.tv certificate subject: %w", err)
	}
	hash, ok := strings.CutPrefix(x.CommonName, "*.")
	hash, ok2 := strings.CutSuffix(hash, ".plex.direct")
	if !ok || !ok2 || hash == "" || strings.Contains(hash, ".") {
		return CertSubject{}, fmt.Errorf("plex.tv certificate subject: unexpected name %q", x.CommonName)
	}
	raw, _ := base64.StdEncoding.DecodeString(x.Subject)
	return CertSubject{CommonName: x.CommonName, Hash: hash, raw: raw}, nil
}

// RequestCert has plex.tv issue the plex.direct certificate, as PMS does: a
// new RSA key, a request carrying the assigned subject, then the signed
// chain once it is ready. reason is "missing" or "expiring" (with the
// seconds the current one has left). Each call uploads one request; plex.tv
// limits how often.
func (c *Client) RequestCert(ctx context.Context, serverToken, reason string, invalidIn int) (certPEM, keyPEM []byte, subj CertSubject, err error) {
	subj, err = c.CertSubject(ctx, serverToken)
	if err != nil {
		return nil, nil, subj, err
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, nil, subj, err
	}
	tmpl := &x509.CertificateRequest{Subject: pkix.Name{CommonName: subj.CommonName}}
	if len(subj.raw) > 0 {
		tmpl.RawSubject = subj.raw
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, tmpl, key)
	if err != nil {
		return nil, nil, subj, err
	}
	csr := pem.EncodeToMemory(&pem.Block{Type: "NEW CERTIFICATE REQUEST", Bytes: der})
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="file"`)
	h.Set("Content-Type", "application/x-pem-file")
	pw, _ := mw.CreatePart(h)
	pw.Write(csr)
	mw.Close()

	dev := serversBase + "/api/v2/devices/" + url.PathEscape(c.MachineID) + "/certificate"
	q := url.Values{"reason": {reason}, "invalidIn": {strconv.Itoa(invalidIn)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, dev+"/csr?"+q.Encode(), &body)
	if err != nil {
		return nil, nil, subj, err
	}
	c.headers(req)
	req.Header.Set("X-Plex-Token", serverToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.do(req)
	if err != nil {
		return nil, nil, subj, err
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, nil, subj, ErrRateLimited
	case resp.StatusCode/100 != 2:
		return nil, nil, subj, fmt.Errorf("plex.tv certificate request: HTTP %d", resp.StatusCode)
	}

	deadline := time.Now().Add(90 * time.Second)
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, dev+"/download", nil)
		if err != nil {
			return nil, nil, subj, err
		}
		c.headers(req)
		req.Header.Set("X-Plex-Token", serverToken)
		req.Header.Set("Accept", "application/x-pem-file, */*;q=0.8")
		resp, err := c.do(req)
		if err == nil {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			switch {
			case resp.StatusCode == http.StatusOK && bytes.Contains(b, []byte("BEGIN CERTIFICATE")):
				return b, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), subj, nil
			case resp.StatusCode != http.StatusAccepted && resp.StatusCode < 500:
				return nil, nil, subj, fmt.Errorf("plex.tv certificate download: HTTP %d", resp.StatusCode)
			}
		}
		if time.Now().After(deadline) {
			return nil, nil, subj, errors.New("plex.tv did not issue the certificate in time")
		}
		select {
		case <-ctx.Done():
			return nil, nil, subj, ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}
