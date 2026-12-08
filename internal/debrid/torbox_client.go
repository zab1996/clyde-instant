// Ported from godver3/mediastorm (backend/services/debrid/torbox_client.go @ 56c5b72).
// mediastorm has no license file; reused with the repo owner's approval as a
// mediastorm contributor. See docs/decisions.md.

package debrid

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/redact"
)

// TorboxClient handles API interactions with Torbox service.
// It implements the Provider interface.
type TorboxClient struct {
	apiKey     string
	httpClient *http.Client
	baseURL    string
}

var (
	_ Provider   = (*TorboxClient)(nil)
	_ Reuser     = (*TorboxClient)(nil)
	_ AutoSelect = (*TorboxClient)(nil)
)

// AutoSelectsFiles implements AutoSelect: TorBox makes every file available.
func (c *TorboxClient) AutoSelectsFiles() {}

// NewTorboxClient creates a new Torbox API client.
func NewTorboxClient(apiKey string) *TorboxClient {
	return &TorboxClient{
		apiKey:     strings.TrimSpace(apiKey),
		httpClient: &http.Client{Timeout: 30 * time.Second},
		baseURL:    "https://api.torbox.app/v1/api",
	}
}

// Name returns the provider identifier.
func (c *TorboxClient) Name() string {
	return "torbox"
}

// torboxResponse is the generic API response wrapper.
type torboxResponse[T any] struct {
	Success bool   `json:"success"`
	Data    T      `json:"data,omitempty"`
	Detail  string `json:"detail"`
	Error   string `json:"error,omitempty"`
}

// torboxCreateTorrentData is the response data from createtorrent endpoint.
type torboxCreateTorrentData struct {
	TorrentID int    `json:"torrent_id"`
	Name      string `json:"name"`
	Hash      string `json:"hash"`
	AuthID    string `json:"auth_id"`
}

// torboxFile represents a file within a torrent.
type torboxFile struct {
	ID        int    `json:"id"`
	MD5       string `json:"md5"`
	S3Path    string `json:"s3_path"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	MimeType  string `json:"mimetype"`
	ShortName string `json:"short_name"`
}

// torboxTorrentInfo contains only the stable fields needed for playback. TorBox
// has changed types on unrelated mylist fields over time, so decoding the full
// torrent record makes playback unnecessarily sensitive to API drift.
type torboxTorrentInfo struct {
	ID            int          `json:"id"`
	Hash          string       `json:"hash"`
	Size          int64        `json:"size"`
	DownloadState string       `json:"download_state"`
	Name          string       `json:"name"`
	CreatedAt     any          `json:"created_at"` // when the account got it
	Files         []torboxFile `json:"files"`
}

// torboxCachedItem represents a cached torrent check result.
type torboxCachedItem struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Hash  string `json:"hash"`
	Files []struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	} `json:"files"`
}

// doRequest performs an HTTP request with authorization.
func (c *TorboxClient) doRequest(req *http.Request) (*http.Response, error) {
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.apiKey))
	req.Header.Set("User-Agent", "Clyde Instant")
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	return resp, redact.Err(err) // requestdl's address holds the API key
}

// AddMagnet adds a magnet link to Torbox and returns the torrent ID.
func (c *TorboxClient) AddMagnet(ctx context.Context, magnetURL string) (*AddMagnetResult, error) {
	if c.apiKey == "" {
		return nil, fmt.Errorf("torbox API key not configured")
	}

	trimmedMagnet := strings.TrimSpace(magnetURL)
	if trimmedMagnet == "" {
		return nil, fmt.Errorf("magnet URL is required")
	}

	endpoint := fmt.Sprintf("%s/torrents/createtorrent", c.baseURL)

	formData := url.Values{}
	formData.Set("magnet", trimmedMagnet)
	formData.Set("seed", "1") // Auto seed
	formData.Set("allow_zip", "false")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(formData.Encode()))
	if err != nil {
		return nil, fmt.Errorf("build add magnet request: %w", err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.doRequest(req)
	if err != nil {
		return nil, fmt.Errorf("add magnet request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("torbox authentication failed: invalid API key")
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", err)
	}

	var result torboxResponse[torboxCreateTorrentData]
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("decode add magnet response: %w", err)
	}

	if !result.Success {
		return nil, fmt.Errorf("add magnet failed: %s (error: %s)", result.Detail, result.Error)
	}

	if result.Data.TorrentID == 0 {
		return nil, fmt.Errorf("add magnet returned no torrent id")
	}

	slog.Debug("torbox: magnet added", "torrent", result.Data.TorrentID, "hash", result.Data.Hash, "name", result.Data.Name)

	return &AddMagnetResult{
		ID:  strconv.Itoa(result.Data.TorrentID),
		URI: trimmedMagnet,
	}, nil
}

// GetTorrentInfo retrieves information about a torrent by ID.
func (c *TorboxClient) GetTorrentInfo(ctx context.Context, torrentID string) (*TorrentInfo, error) {
	if c.apiKey == "" {
		return nil, fmt.Errorf("torbox API key not configured")
	}

	trimmedID := strings.TrimSpace(torrentID)
	if trimmedID == "" {
		return nil, fmt.Errorf("torrent ID is required")
	}

	// ID 0 is invalid - Torbox uses positive integers for torrent IDs
	if trimmedID == "0" {
		return nil, fmt.Errorf("invalid torrent ID: 0 (torrent may not have been added)")
	}

	endpoint := fmt.Sprintf("%s/torrents/mylist?id=%s&bypass_cache=true", c.baseURL, trimmedID) // the cached list lacks a torrent just added

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build torrent info request: %w", err)
	}

	resp, err := c.doRequest(req)
	if err != nil {
		return nil, fmt.Errorf("torrent info request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("torbox authentication failed: invalid API key")
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", err)
	}

	torrent, err := parseTorboxTorrentInfoResponse(body, trimmedID)
	if err != nil {
		return nil, err
	}

	// Convert to provider-agnostic TorrentInfo
	info := &TorrentInfo{
		ID:       strconv.Itoa(torrent.ID),
		Filename: torrent.Name,
		Hash:     torrent.Hash,
		Bytes:    torrent.Size,
		Status:   c.mapDownloadState(torrent.DownloadState),
		Added:    createdAt(torrent.CreatedAt),
		Files:    make([]File, 0, len(torrent.Files)),
		Links:    make([]string, 0, len(torrent.Files)),
	}

	// Convert files
	for _, f := range torrent.Files {
		info.Files = append(info.Files, File{
			ID:       f.ID,
			Path:     f.Name,
			Bytes:    f.Size,
			Selected: 1, // Torbox auto-selects all files
		})
		// Generate download link for each file
		// Format: torrent_id:file_id (we'll resolve actual URL in UnrestrictLink)
		info.Links = append(info.Links, fmt.Sprintf("%d:%d", torrent.ID, f.ID))
	}

	return info, nil
}

func createdAt(v any) string {
	s, _ := v.(string)
	return s
}

// addSlack allows for TorBox's clock and ours differing a little.
const addSlack = 30 * time.Second

// WasThere implements Reuser: adding a torrent the account already holds
// answers with the existing one, recognised by when it was created.
func (c *TorboxClient) WasThere(info *TorrentInfo, since time.Time) bool {
	if info == nil {
		return true
	}
	t, err := time.Parse(time.RFC3339, info.Added)
	if err != nil { // some answers leave the zone out; they are in UTC
		t, err = time.Parse("2006-01-02T15:04:05", info.Added)
	}
	return err != nil || t.Before(since.Add(-addSlack))
}

func parseTorboxTorrentInfoResponse(body []byte, torrentID string) (torboxTorrentInfo, error) {
	var envelope torboxResponse[json.RawMessage]
	if err := json.Unmarshal(body, &envelope); err != nil {
		return torboxTorrentInfo{}, fmt.Errorf("decode torrent info response: %w", err)
	}
	if !envelope.Success {
		return torboxTorrentInfo{}, fmt.Errorf("get torrent info failed: %s (error: %s)", envelope.Detail, envelope.Error)
	}

	targetID, err := strconv.Atoi(strings.TrimSpace(torrentID))
	if err != nil || targetID <= 0 {
		return torboxTorrentInfo{}, fmt.Errorf("invalid torrent ID: %s", torrentID)
	}

	data := bytes.TrimSpace(envelope.Data)
	if len(data) == 0 {
		return torboxTorrentInfo{}, fmt.Errorf("decode torrent info response: missing data")
	}

	switch data[0] {
	case '{':
		var torrent torboxTorrentInfo
		if err := json.Unmarshal(data, &torrent); err != nil {
			return torboxTorrentInfo{}, fmt.Errorf("decode torrent info object: %w", err)
		}
		if torrent.ID != targetID {
			return torboxTorrentInfo{}, fmt.Errorf("torrent ID %s not found in Torbox response", torrentID)
		}
		return torrent, nil
	case '[':
		var torrents []torboxTorrentInfo
		if err := json.Unmarshal(data, &torrents); err != nil {
			return torboxTorrentInfo{}, fmt.Errorf("decode torrent info array: %w", err)
		}
		for _, torrent := range torrents {
			if torrent.ID == targetID {
				return torrent, nil
			}
		}
		return torboxTorrentInfo{}, fmt.Errorf("torrent ID %s not found in Torbox response", torrentID)
	default:
		return torboxTorrentInfo{}, fmt.Errorf("decode torrent info response: unsupported data shape")
	}
}

// mapDownloadState converts Torbox download states to provider-agnostic status.
func (c *TorboxClient) mapDownloadState(state string) string {
	switch strings.ToLower(state) {
	case "cached", "completed":
		return "downloaded"
	case "downloading", "metadl", "checkingresumedata":
		return "downloading"
	case "paused":
		return "paused"
	case "uploading":
		return "uploading"
	default:
		return state
	}
}

// SelectFiles is a no-op for Torbox since files are auto-selected.
// Torbox doesn't require explicit file selection like Real-Debrid.
func (c *TorboxClient) SelectFiles(ctx context.Context, torrentID string, fileIDs string) error {
	return nil
}

// DeleteTorrent removes a torrent from Torbox.
func (c *TorboxClient) DeleteTorrent(ctx context.Context, torrentID string) error {
	if c.apiKey == "" {
		return fmt.Errorf("torbox API key not configured")
	}

	trimmedID := strings.TrimSpace(torrentID)
	if trimmedID == "" {
		return fmt.Errorf("torrent ID is required")
	}

	id, err := strconv.Atoi(trimmedID)
	if err != nil {
		return fmt.Errorf("invalid torrent ID: %w", err)
	}

	endpoint := fmt.Sprintf("%s/torrents/controltorrent", c.baseURL)

	payload := map[string]interface{}{
		"torrent_id": id,
		"operation":  "delete",
	}

	jsonBody, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal delete request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(jsonBody)))
	if err != nil {
		return fmt.Errorf("build delete torrent request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.doRequest(req)
	if err != nil {
		return fmt.Errorf("delete torrent request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("torbox authentication failed: invalid API key")
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response body: %w", err)
	}

	var result torboxResponse[interface{}]
	if err := json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("decode delete response: %w", err)
	}

	if !result.Success {
		return fmt.Errorf("delete torrent failed: %s (error: %s)", result.Detail, result.Error)
	}

	slog.Debug("torbox: torrent removed", "torrent", torrentID)
	return nil
}

// UnrestrictLink converts a Torbox link reference to an actual download URL.
// For Torbox, the "link" is in format "torrent_id:file_id" and we call requestdl.
func (c *TorboxClient) UnrestrictLink(ctx context.Context, link string) (*UnrestrictResult, error) {
	if c.apiKey == "" {
		return nil, fmt.Errorf("torbox API key not configured")
	}

	trimmedLink := strings.TrimSpace(link)
	if trimmedLink == "" {
		return nil, fmt.Errorf("link is required")
	}

	// Parse torrent_id:file_id format
	parts := strings.SplitN(trimmedLink, ":", 2)
	if len(parts) != 2 {
		return nil, fmt.Errorf("invalid link format, expected torrent_id:file_id, got: %s", link)
	}

	torrentID := parts[0]
	fileID := parts[1]

	// Build requestdl URL
	endpoint := fmt.Sprintf("%s/torrents/requestdl?token=%s&torrent_id=%s&file_id=%s",
		c.baseURL, url.QueryEscape(c.apiKey), torrentID, fileID)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build requestdl request: %w", err)
	}

	resp, err := c.doRequest(req)
	if err != nil {
		return nil, fmt.Errorf("requestdl request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("torbox authentication failed: invalid API key")
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", err)
	}

	// Try parsing as object response first
	var result torboxResponse[interface{}]
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("decode requestdl response: %w", err)
	}

	if !result.Success {
		return nil, fmt.Errorf("requestdl failed: %s (error: %s)", result.Detail, result.Error)
	}

	// The data field can be a string (the URL directly) or an object with "link" field
	var downloadURL string
	switch data := result.Data.(type) {
	case string:
		downloadURL = data
	case map[string]interface{}:
		if link, ok := data["link"].(string); ok {
			downloadURL = link
		}
	}

	if downloadURL == "" {
		return nil, fmt.Errorf("no download URL returned from Torbox")
	}

	slog.Debug("torbox: link made", "torrent", torrentID, "file", fileID)

	return &UnrestrictResult{
		ID:          fmt.Sprintf("%s:%s", torrentID, fileID),
		DownloadURL: downloadURL,
	}, nil
}

// CheckInstantAvailability checks if a torrent hash is cached on Torbox.
func (c *TorboxClient) CheckInstantAvailability(ctx context.Context, infoHash string) (bool, error) {
	results, err := c.CheckInstantAvailabilityBulk(ctx, []string{infoHash})
	if err != nil {
		return false, err
	}
	return results[strings.ToLower(strings.TrimSpace(infoHash))], nil
}

// CheckInstantAvailabilityBulk checks if torrent hashes are cached on Torbox.
func (c *TorboxClient) CheckInstantAvailabilityBulk(ctx context.Context, infoHashes []string) (map[string]bool, error) {
	if c.apiKey == "" {
		return nil, fmt.Errorf("torbox API key not configured")
	}

	normalizedHashes := make([]string, 0, len(infoHashes))
	seen := make(map[string]bool, len(infoHashes))
	for _, infoHash := range infoHashes {
		normalizedHash := strings.ToLower(strings.TrimSpace(infoHash))
		if normalizedHash == "" || seen[normalizedHash] {
			continue
		}
		seen[normalizedHash] = true
		normalizedHashes = append(normalizedHashes, normalizedHash)
	}
	if len(normalizedHashes) == 0 {
		return map[string]bool{}, fmt.Errorf("info hash is required")
	}

	values := url.Values{}
	values.Set("hash", strings.Join(normalizedHashes, ","))
	values.Set("list_files", "true")
	endpoint := fmt.Sprintf("%s/torrents/checkcached?%s", c.baseURL, values.Encode())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build check cached request: %w", err)
	}

	resp, err := c.doRequest(req)
	if err != nil {
		return nil, fmt.Errorf("check cached request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("torbox authentication failed: invalid API key")
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", err)
	}

	cachedHashes, detail, err := parseTorboxCheckCachedResponse(body)
	if err != nil {
		return nil, err
	}

	if detail != "" {
		// Not an error, just not cached
		slog.Warn("torbox: cache check refused", "detail", detail)
		return map[string]bool{}, nil
	}

	results := make(map[string]bool, len(normalizedHashes))
	for _, normalizedHash := range normalizedHashes {
		results[normalizedHash] = cachedHashes[normalizedHash]
	}
	return results, nil
}

func parseTorboxCheckCachedResponse(body []byte) (map[string]bool, string, error) {
	var result torboxResponse[json.RawMessage]
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, "", fmt.Errorf("decode check cached response: %w", err)
	}

	if !result.Success {
		return map[string]bool{}, result.Detail, nil
	}

	cachedHashes := make(map[string]bool)
	if len(result.Data) == 0 || string(result.Data) == "null" {
		return cachedHashes, "", nil
	}

	var keyed map[string]torboxCachedItem
	if err := json.Unmarshal(result.Data, &keyed); err == nil {
		for key, item := range keyed {
			hash := strings.ToLower(strings.TrimSpace(item.Hash))
			if hash == "" {
				hash = strings.ToLower(strings.TrimSpace(key))
			}
			if hash != "" {
				cachedHashes[hash] = true
			}
		}
		return cachedHashes, "", nil
	}

	var listed []torboxCachedItem
	if err := json.Unmarshal(result.Data, &listed); err == nil {
		for _, item := range listed {
			hash := strings.ToLower(strings.TrimSpace(item.Hash))
			if hash != "" {
				cachedHashes[hash] = true
			}
		}
		return cachedHashes, "", nil
	}

	var generic map[string]interface{}
	if err := json.Unmarshal(result.Data, &generic); err == nil {
		for key := range generic {
			hash := strings.ToLower(strings.TrimSpace(key))
			if hash != "" {
				cachedHashes[hash] = true
			}
		}
		return cachedHashes, "", nil
	}

	return nil, "", fmt.Errorf("decode check cached data: unsupported response shape")
}
