// Package anime holds what anime needs beyond ordinary TV: Kitsu ids
// (Torrentio lists anime by Kitsu id and absolute episode number) and
// absolute numbering.
package anime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

var client = &http.Client{Timeout: 10 * time.Second}

// Kitsu finds Kitsu ids, cached for the life of the process.
type Kitsu struct {
	mu    sync.Mutex
	cache map[string]int
}

func NewKitsu() *Kitsu { return &Kitsu{cache: map[string]int{}} }

// ID returns the Kitsu id of the TV series named title that began in year
// (within a year; 0 when unknown), or 0 when Kitsu has none.
func (k *Kitsu) ID(ctx context.Context, title string, year int) (int, error) {
	key := strings.ToLower(title) + "|" + strconv.Itoa(year)
	k.mu.Lock()
	if id, ok := k.cache[key]; ok {
		k.mu.Unlock()
		return id, nil
	}
	k.mu.Unlock()
	q := url.Values{"filter[text]": {title}, "filter[subtype]": {"TV"}, "page[limit]": {"10"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://kitsu.io/api/edge/anime?"+q.Encode(), nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/vnd.api+json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("kitsu: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Data []struct {
			ID         string `json:"id"`
			Attributes struct {
				CanonicalTitle string            `json:"canonicalTitle"`
				Titles         map[string]string `json:"titles"`
				StartDate      string            `json:"startDate"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return 0, err
	}
	id := 0
	want := normalize(title)
	for _, d := range body.Data {
		a := d.Attributes
		y := 0
		if len(a.StartDate) >= 4 {
			y, _ = strconv.Atoi(a.StartDate[:4])
		}
		if year != 0 && (y < year-1 || y > year+1) {
			continue
		}
		names := []string{a.CanonicalTitle}
		for _, t := range a.Titles {
			names = append(names, t)
		}
		for _, n := range names {
			// A title with no Latin letters is compared as written.
			if normalize(n) == want && (want != "" || strings.EqualFold(n, title)) {
				id, _ = strconv.Atoi(d.ID)
				break
			}
		}
		if id != 0 {
			break
		}
	}
	k.mu.Lock()
	k.cache[key] = id
	k.mu.Unlock()
	return id, nil
}

func normalize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}
