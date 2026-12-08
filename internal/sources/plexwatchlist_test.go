package sources

import (
	"encoding/json"
	"testing"
)

// Plex sends both "guid" (a plex:// string) and "Guid" (the id list), in
// either order; the list must survive.
func TestGuidsAcceptBothShapes(t *testing.T) {
	for _, raw := range []string{
		`{"ratingKey":"1","guid":"plex://movie/5d77","Guid":[{"id":"imdb://tt0133093"},{"id":"tmdb://603"}]}`,
		`{"ratingKey":"1","Guid":[{"id":"tmdb://603"}],"guid":"plex://movie/5d77"}`,
	} {
		var it plexItem
		if err := json.Unmarshal([]byte(raw), &it); err != nil {
			t.Fatal(err)
		}
		if got := tmdbFromGuids(it); got != 603 {
			t.Errorf("%s: tmdb %d, want 603", raw, got)
		}
	}
}
