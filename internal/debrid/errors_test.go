// Ported from godver3/mediastorm (backend/services/debrid/errors_test.go @ 56c5b72).
// mediastorm has no license file; reused with the repo owner's approval as a
// mediastorm contributor. See docs/decisions.md.

package debrid

import (
	"context"
	"fmt"
	"testing"
)

func TestIsProviderUnavailableErrorIgnoresCanceledSourceRequest(t *testing.T) {
	err := fmt.Errorf("stream aborted: %w", &SourceError{
		Provider: "test",
		Err:      context.Canceled,
	})
	if IsProviderUnavailableError(err) {
		t.Fatalf("IsProviderUnavailableError(%v) = true, want false", err)
	}
}

func TestIsProviderUnavailableErrorIncludesSourceDeadline(t *testing.T) {
	err := &SourceError{Provider: "test", Err: context.DeadlineExceeded}
	if !IsProviderUnavailableError(err) {
		t.Fatalf("IsProviderUnavailableError(%v) = false, want true", err)
	}
}
