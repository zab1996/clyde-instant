package debrid

import (
	"fmt"
	"net/url"
	"strings"
)

// safeURLForLog keeps scheme, host and path; query strings (which carry
// tokens and hashes) and magnets are redacted. Stand-in for mediastorm's
// requestsecurity.URLForLog.
func safeURLForLog(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(rawURL), "magnet:") {
		return "magnet:[redacted]"
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		if strings.ContainsAny(rawURL, "?&") {
			return "[redacted-url]"
		}
		return rawURL
	}
	return u.Scheme + "://" + u.Host + u.Path
}

// RestrictedTermError reports a release skipped because its title matches a
// provider-restricted term (mediastorm's resolution_restrictions.go).
type RestrictedTermError struct {
	Provider string
	Title    string
	Term     string
}

func (e *RestrictedTermError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("%s resolution skipped: release title matches restricted term %q", e.Provider, e.Term)
}
