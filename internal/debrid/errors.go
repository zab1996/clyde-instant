// Ported from godver3/mediastorm (backend/services/debrid/errors.go @ 56c5b72).
// mediastorm has no license file; reused with the repo owner's approval as a
// mediastorm contributor. See docs/decisions.md.

package debrid

import (
	"errors"
	"fmt"
)

// ErrBlocked means the provider has banned the torrent (a takedown): asking
// again gives the same answer.
var ErrBlocked = errors.New("blocked this torrent")

// ProviderError preserves structured provider API failures with the
// provider's own code and message.
type ProviderError struct {
	Provider   string
	Operation  string
	StatusCode int
	Code       int
	Message    string
	Body       string
}

func (e *ProviderError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != 0 || e.Message != "" {
		return fmt.Sprintf("%s %s failed with status %d: %s (code: %d)", e.Provider, e.Operation, e.StatusCode, e.Message, e.Code)
	}
	if e.Body != "" {
		return fmt.Sprintf("%s %s failed with status %d: %s", e.Provider, e.Operation, e.StatusCode, e.Body)
	}
	return fmt.Sprintf("%s %s failed with status %d", e.Provider, e.Operation, e.StatusCode)
}
