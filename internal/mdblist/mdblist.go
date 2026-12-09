// Package mdblist reads public lists from mdblist.com. A public list is
// served as JSON at its address plus /json, without an API key; each item's
// id is its TMDB id.
package mdblist

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Base is mdblist.com's address (tests point it elsewhere).
var Base = "https://mdblist.com"

var client = &http.Client{Timeout: 20 * time.Second}

// Path turns what someone pasted (a list's address, or "user/list") into the
// list's path "user/list"; "" when it is not a list.
func Path(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.Index(s, "/lists/"); i >= 0 {
		s = s[i+len("/lists/"):]
	} else if strings.Contains(s, "://") || strings.Contains(s, "mdblist.com") {
		return ""
	}
	s = strings.TrimSuffix(strings.Trim(s, "/"), "/json")
	parts := strings.Split(strings.Trim(s, "/"), "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return parts[0] + "/" + parts[1]
}

// Items are a public list's TMDB ids, films and series apart, in the list's
// order. Adult titles are left out.
func Items(ctx context.Context, path string) (movies, shows []int, err error) {
	parts := strings.Split(path, "/")
	if len(parts) != 2 {
		return nil, nil, fmt.Errorf("mdblist: %q is not user/list", path)
	}
	u := Base + "/lists/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]) + "/json"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("mdblist %s: %s", path, resp.Status)
	}
	var items []struct {
		ID        int    `json:"id"`
		Adult     int    `json:"adult"`
		MediaType string `json:"mediatype"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&items); err != nil {
		// A private or missing list answers with an object, not a list.
		return nil, nil, fmt.Errorf("mdblist %s: not a public list (%v)", path, err)
	}
	for _, it := range items {
		switch {
		case it.ID <= 0 || it.Adult != 0:
		case it.MediaType == "show":
			shows = append(shows, it.ID)
		case it.MediaType == "movie":
			movies = append(movies, it.ID)
		}
	}
	return movies, shows, nil
}
