// Package redact keeps credentials out of errors and logs. Links are the
// usual leak: add-on addresses hold debrid keys in their path, and indexer,
// TorBox and Plex requests carry a key or token in their query.
package redact

import (
	"errors"
	"net/url"
	"regexp"
)

// Err drops the address from an HTTP client's error ("Get \"https://...\":
// timeout" becomes "timeout"). What went wrong is kept and can still be
// matched with errors.Is and errors.As.
func Err(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err
	}
	return err
}

var link = regexp.MustCompile(`(?i)\b(https?://)(?:[^/\s'"@]*@)?([^/\s'"?#]+)[^\s'"]*`)

// Links shortens every link in text to its site, for messages of other
// programs (ffmpeg quotes the link it was given).
func Links(text string) string { return link.ReplaceAllString(text, "${1}${2}/…") }
