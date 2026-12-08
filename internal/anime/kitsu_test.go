package anime

import (
	"context"
	"testing"
)

func TestKitsuLive(t *testing.T) {
	if testing.Short() {
		t.Skip("network")
	}
	id, err := NewKitsu().ID(context.Background(), "Dragon Ball", 1986)
	if err != nil {
		t.Skip(err)
	}
	if id != 199 {
		t.Errorf("Dragon Ball (1986) = kitsu %d, want 199", id)
	}
}
