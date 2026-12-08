// Ported from godver3/mediastorm (backend/services/debrid/provider.go @ 56c5b72).
// mediastorm has no license file; reused with the repo owner's approval as a
// mediastorm contributor. See docs/decisions.md.

package debrid

import (
	"context"
	"errors"
	"time"
)

// ErrInstantAvailabilityUnsupported is returned by CheckInstantAvailability when
// the provider has no cache lookup that avoids adding the torrent.
var ErrInstantAvailabilityUnsupported = errors.New("instant availability not supported")

// Provider defines the interface that all debrid providers must implement.
// This abstraction allows the debrid services to work with any provider
// without provider-specific switch statements.
type Provider interface {
	// Name returns the provider identifier (e.g., "realdebrid", "torbox").
	Name() string

	// AddMagnet adds a magnet link and returns the torrent/download ID.
	AddMagnet(ctx context.Context, magnetURL string) (*AddMagnetResult, error)

	// GetTorrentInfo retrieves information about a torrent by ID.
	GetTorrentInfo(ctx context.Context, torrentID string) (*TorrentInfo, error)

	// SelectFiles selects which files to download from a torrent.
	// Pass "all" to select all files, or a comma-separated list of file IDs.
	SelectFiles(ctx context.Context, torrentID string, fileIDs string) error

	// DeleteTorrent removes a torrent from the provider.
	DeleteTorrent(ctx context.Context, torrentID string) error

	// UnrestrictLink converts a restricted link to an actual download URL.
	UnrestrictLink(ctx context.Context, link string) (*UnrestrictResult, error)

	// CheckInstantAvailability checks if a torrent hash is cached. Providers
	// without a cache lookup return ErrInstantAvailabilityUnsupported.
	CheckInstantAvailability(ctx context.Context, infoHash string) (bool, error)
}

// InstantAvailabilityBulkProvider is implemented by providers that can check
// multiple info hashes in a single provider API request.
type InstantAvailabilityBulkProvider interface {
	CheckInstantAvailabilityBulk(ctx context.Context, infoHashes []string) (map[string]bool, error)
}

// Reuser is implemented by providers that answer an add with the torrent
// the account already had, instead of a new entry. Such a torrent belongs to
// the owner (or to another program on the account) and must never be removed
// as if this server had just added it.
type Reuser interface {
	// WasThere reports whether the torrent was on the account before since;
	// also true when that cannot be told.
	WasThere(info *TorrentInfo, since time.Time) bool
}

// AddMagnetResult contains the result of adding a magnet link.
type AddMagnetResult struct {
	ID  string // Provider-specific torrent/download ID
	URI string // Optional: URI for the added item
}

// UnrestrictResult contains the result of unrestricting a link.
type UnrestrictResult struct {
	ID          string // Provider-specific ID
	Filename    string // Resolved filename
	MimeType    string // MIME type of the file
	Filesize    int64  // Size in bytes
	DownloadURL string // Direct download URL
}

// Warmer is implemented by providers whose connection takes long to set up.
type Warmer interface {
	// Warm opens the connection when it was not used for a while, so it is
	// ready when a release is tried.
	Warm(ctx context.Context)
}

// AutoSelect is implemented by providers that make every file of a torrent
// available on their own, so no file has to be picked and the torrent's
// details need not be read again.
type AutoSelect interface {
	AutoSelectsFiles()
}
