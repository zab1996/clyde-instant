// Package logbuf keeps the most recent log lines in memory for the web UI's
// Logs page. It is an io.Writer placed beside stderr under slog's text
// handler, so it sees exactly what is logged.
package logbuf

import (
	"bytes"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Line is one log record.
type Line struct {
	Seq   int       `json:"seq"`
	Time  time.Time `json:"time"`
	Level string    `json:"level"` // DEBUG, INFO, WARN, ERROR
	Msg   string    `json:"msg"`
	Text  string    `json:"text"` // the record's attributes after msg
}

// Ring holds the last Max lines.
type Ring struct {
	Max int

	mu      sync.Mutex
	lines   []Line
	seq     int
	partial []byte

	file      *os.File // persist.go; nil: memory only
	path      string
	fileBytes int64
}

func New(max int) *Ring { return &Ring{Max: max} }

var (
	timeRe  = regexp.MustCompile(`^time=(\S+)`)
	levelRe = regexp.MustCompile(`\blevel=(\w+)`)
	msgRe   = regexp.MustCompile(`\bmsg=("(?:[^"\\]|\\.)*"|\S+)`)
	// Tokens never belong on a page: X-Plex-Token values and api keys.
	secretRe = regexp.MustCompile(`(?i)((?:x-plex-token|apikey|api_key|token)=)[^&\s"\\\\]+`)
)

// Redact hides tokens and API keys in log output on its way to w.
func Redact(w io.Writer) io.Writer { return redactWriter{w} }

type redactWriter struct{ w io.Writer }

func (r redactWriter) Write(p []byte) (int, error) {
	if _, err := r.w.Write(secretRe.ReplaceAll(p, []byte("${1}…"))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Write takes slog text output (whole lines, possibly several).
func (r *Ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	data := append(r.partial, p...)
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		line := secretRe.ReplaceAllString(string(data[:i]), "${1}…")
		r.add(line)
		r.save(line)
		data = data[i+1:]
	}
	r.partial = append([]byte(nil), data...)
	return len(p), nil
}

func (r *Ring) add(raw string) {
	raw = secretRe.ReplaceAllString(raw, "${1}…")
	l := Line{Text: raw, Level: "INFO", Time: time.Now()}
	if m := timeRe.FindStringSubmatch(raw); m != nil {
		if t, err := time.Parse(time.RFC3339Nano, m[1]); err == nil {
			l.Time = t
		}
	}
	if m := levelRe.FindStringSubmatch(raw); m != nil {
		l.Level = strings.ToUpper(m[1])
	}
	if loc := msgRe.FindStringSubmatchIndex(raw); loc != nil {
		l.Msg = strings.Trim(raw[loc[2]:loc[3]], `"`)
		l.Text = strings.TrimSpace(raw[loc[1]:])
	}
	r.seq++
	l.Seq = r.seq
	r.lines = append(r.lines, l)
	if max := r.Max; max > 0 && len(r.lines) > max {
		r.lines = append([]Line(nil), r.lines[len(r.lines)-max:]...)
	}
}

var levelRank = map[string]int{"DEBUG": 0, "INFO": 1, "WARN": 2, "ERROR": 3}

// Query returns lines after seq at or above minLevel containing q (case
// insensitive), at most limit of the newest, and the last seq seen.
func (r *Ring) Query(after int, minLevel, q string, limit int) ([]Line, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	q = strings.ToLower(q)
	min := levelRank[strings.ToUpper(minLevel)]
	var out []Line
	for _, l := range r.lines {
		if l.Seq <= after || levelRank[l.Level] < min {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(l.Msg+" "+l.Text), q) {
			continue
		}
		out = append(out, l)
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, r.seq
}
