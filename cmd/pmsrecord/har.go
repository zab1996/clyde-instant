package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// HAR import: a browser's own network capture sees every connection Plex Web
// picks (plex.direct TLS, container address, ...), which a proxy cannot.

type harFile struct {
	Log struct {
		Entries []harEntry `json:"entries"`
	} `json:"log"`
}

type harNV struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type harEntry struct {
	Started time.Time `json:"startedDateTime"`
	Time    float64   `json:"time"`
	Request struct {
		Method   string  `json:"method"`
		URL      string  `json:"url"`
		Headers  []harNV `json:"headers"`
		PostData *struct {
			Text string `json:"text"`
		} `json:"postData"`
	} `json:"request"`
	Response struct {
		Status  int     `json:"status"`
		Headers []harNV `json:"headers"`
		Content struct {
			MimeType string `json:"mimeType"`
			Text     string `json:"text"`
			Encoding string `json:"encoding"`
		} `json:"content"`
	} `json:"response"`
}

func harHeaders(nv []harNV) map[string]string {
	out := make(map[string]string, len(nv))
	for _, h := range nv {
		if strings.HasPrefix(h.Name, ":") {
			continue
		}
		v := redact(h.Value)
		if isSecretHeader(h.Name) {
			v = "REDACTED"
		}
		if prev, ok := out[h.Name]; ok {
			v = prev + ", " + v
		}
		out[h.Name] = v
	}
	return out
}

// isPMSHost keeps only traffic to the media server itself.
func isPMSHost(host string) bool {
	h := strings.ToLower(host)
	return strings.Contains(h, ".plex.direct") || strings.HasPrefix(h, "127.0.0.1") ||
		strings.HasPrefix(h, "localhost") || strings.HasPrefix(h, "172.")
}

func importHAR(harPath, outDir string) (string, int, error) {
	raw, err := os.ReadFile(harPath)
	if err != nil {
		return "", 0, err
	}
	var hf harFile
	if err := json.Unmarshal(raw, &hf); err != nil {
		return "", 0, fmt.Errorf("parse HAR: %w", err)
	}
	// Learn every token first so it is scrubbed wherever it reappears.
	for _, e := range hf.Log.Entries {
		if u, err := url.Parse(e.Request.URL); err == nil {
			rememberToken(u.Query().Get("X-Plex-Token"))
		}
		for _, h := range e.Request.Headers {
			if strings.EqualFold(h.Name, "X-Plex-Token") {
				rememberToken(h.Value)
			}
		}
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", 0, err
	}
	base := strings.TrimSuffix(filepath.Base(harPath), filepath.Ext(harPath))
	path := filepath.Join(outDir, "har-"+base+".jsonl")
	f, err := os.Create(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	enc := json.NewEncoder(f)

	n := 0
	for _, e := range hf.Log.Entries {
		u, err := url.Parse(e.Request.URL)
		if err != nil || !isPMSHost(u.Host) || strings.HasPrefix(u.Path, "/web/") {
			continue
		}
		x := &exchange{
			Time:    e.Started,
			Method:  e.Request.Method,
			URL:     redact(u.RequestURI()),
			ReqHdr:  harHeaders(e.Request.Headers),
			Status:  e.Response.Status,
			RespHdr: harHeaders(e.Response.Headers),
			Millis:  int64(e.Time),
		}
		if e.Request.PostData != nil {
			x.ReqBody = redact(e.Request.PostData.Text)
		}
		c := e.Response.Content
		switch {
		case !isText(c.MimeType):
			x.Skipped = "binary " + c.MimeType
		case c.Encoding == "base64":
			x.Skipped = "base64 body " + c.MimeType
		case len(c.Text) > maxBody:
			x.RespBody = redact(c.Text[:maxBody])
			x.Skipped = "truncated at 512KiB"
		default:
			x.RespBody = redact(c.Text)
		}
		if err := enc.Encode(x); err != nil {
			return "", n, err
		}
		n++
	}
	return path, n, nil
}
