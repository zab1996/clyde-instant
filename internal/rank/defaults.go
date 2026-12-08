package rank

import (
	_ "embed"
	"encoding/json"
)

//go:embed defaults.json
var defaultsJSON []byte

// DefaultVersion is the one that is active on a new install.
const DefaultVersion = "1080p"

// Defaults are the Versions of a new install: 1080p, its fallback for titles
// that only exist in less, and 4k. No scraper or indexer is preferred.
func Defaults() map[string]Version {
	var out map[string]Version
	if err := json.Unmarshal(defaultsJSON, &out); err != nil {
		panic("rank: defaults.json: " + err.Error())
	}
	return out
}
