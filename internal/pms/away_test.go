package pms

import (
	"net/http/httptest"
	"testing"
)

// Home is the private network (and this machine); everything else is away:
// friends, mobile data, the forwarded port, Plex's relay.
func TestAwayIsAnythingButTheHomeNetwork(t *testing.T) {
	for addr, away := range map[string]bool{
		"192.168.2.40:51000": false, "10.0.0.5:1": false, "172.20.1.1:1": false,
		"127.0.0.1:5": false, "[::1]:5": false, "[fd00::1]:5": false, "[fe80::1]:5": false,
		"174.91.157.10:6000": true, "8.8.8.8:443": true, "[2606:4700::1111]:443": true,
	} {
		r := httptest.NewRequest("GET", "/library/sections", nil)
		r.RemoteAddr = addr
		if got := Away(withAway(r).Context()); got != away {
			t.Errorf("%s: away = %v, want %v", addr, got, away)
		}
	}
}
