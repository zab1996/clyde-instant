package pms

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

func playerRequest(path string) *http.Request {
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("X-Plex-Client-Identifier", "roku-1")
	return req
}

// A stopped timeline stops that title's conversions (Roku and Android often
// never call transcode stop); a late stop for the title before does not
// touch the one now playing.
func TestStoppedTimelineEndsItsConversionsOnly(t *testing.T) {
	var ended []string
	ss := &sessions{ended: func(ids []string) { ended = append(ended, ids...) }}
	ep1, ep2 := &catalog.Movie{ID: 1}, &catalog.Movie{ID: 2}

	ss.touch(playerRequest("/"), ep1, nil)
	ss.bindTranscode(playerRequest("/"), "tc-1", ep1)
	// Up Next: episode 2 starts before episode 1's stop arrives.
	ss.touch(playerRequest("/"), ep2, nil)
	ss.bindTranscode(playerRequest("/"), "tc-2", ep2)

	ss.timeline(playerRequest("/:/timeline?ratingKey=1&state=stopped"), ep1)
	if len(ended) != 0 {
		t.Fatalf("late stop for episode 1 stopped %v", ended)
	}
	if got := ss.list(); len(got) != 1 || got[0].MovieID != 2 {
		t.Fatalf("late stop ended the playing session: %+v", got)
	}

	ss.timeline(playerRequest("/:/timeline?ratingKey=2&state=stopped"), ep2)
	if !slices.Equal(ended, []string{"tc-2"}) {
		t.Fatalf("stopped = %v, want [tc-2]", ended)
	}
	if n := len(ss.list()); n != 0 {
		t.Errorf("%d sessions after stop", n)
	}
}

// A client gone silent (app killed, TV off) has its conversions stopped
// when its session is swept.
func TestSilentClientConversionsStop(t *testing.T) {
	var ended []string
	ss := &sessions{ended: func(ids []string) { ended = append(ended, ids...) }}
	m := &catalog.Movie{ID: 1}
	ss.touch(playerRequest("/"), m, nil)
	ss.bindTranscode(playerRequest("/"), "tc-1", m)
	ss.list()
	if len(ended) != 0 {
		t.Fatalf("active session stopped: %v", ended)
	}
	ss.mu.Lock()
	ss.byClient["roku-1"].LastSeen = time.Now().Add(-sessionIdle - time.Second)
	ss.mu.Unlock()
	ss.list()
	if !slices.Equal(ended, []string{"tc-1"}) {
		t.Fatalf("stopped = %v, want [tc-1]", ended)
	}
}

// A client that stops reading without closing its connection releases the
// handler (and with it the debrid link or Usenet source) once a write has
// waited out the stall deadline.
func TestStalledClientReleasesTheHandler(t *testing.T) {
	done := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w = stallGuard(w, 200*time.Millisecond)
		chunk := make([]byte, 1<<20)
		for range 1024 { // far more than socket buffers hold
			if _, err := w.Write(chunk); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}))
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\n\r\n") // and never read
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the whole body went to a client that read nothing")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("write to a stalled client still blocked")
	}
}
