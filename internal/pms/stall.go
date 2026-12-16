package pms

import (
	"net/http"
	"time"
)

// The server has no write timeout (a film plays for hours), so a client
// that stops reading without closing its connection (a TV put to sleep, a
// phone that lost Wi-Fi) would block a write forever, holding its debrid
// link or Usenet connections. Each write gets its own deadline instead;
// net/http clears it when the request ends, so a kept-alive connection
// serves later requests untouched.
const (
	// stalledRead is for a file read or a Matroska stream: as long as a
	// paused player can sit on an open read; it asks again on resume.
	stalledRead = 15 * time.Minute
	// stalledSegment is for one short segment, written once it is ready.
	stalledSegment = 5 * time.Minute
)

// stallGuard returns w with a deadline d armed before every write and flush.
func stallGuard(w http.ResponseWriter, d time.Duration) http.ResponseWriter {
	return &deadlineWriter{ResponseWriter: w, rc: http.NewResponseController(w), d: d}
}

type deadlineWriter struct {
	http.ResponseWriter
	rc *http.ResponseController
	d  time.Duration
}

func (w *deadlineWriter) arm() { _ = w.rc.SetWriteDeadline(time.Now().Add(w.d)) } // no-op in tests' recorders

func (w *deadlineWriter) Write(b []byte) (int, error) {
	w.arm()
	return w.ResponseWriter.Write(b)
}

// FlushError flushes under the same deadline: a flush is where a write to a
// client that stopped reading blocks.
func (w *deadlineWriter) FlushError() error {
	w.arm()
	return w.rc.Flush()
}

func (w *deadlineWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
