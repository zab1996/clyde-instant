package subtitles

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/lang"
)

// OpenSubtitles is opensubtitles.com's REST API. Searching is free; each
// download counts against a daily quota (5 without an account, 20 or more
// signed in), which is why downloads only happen on Play.
type OpenSubtitles struct {
	Key, Username, Password string
	Base                    string // default https://api.opensubtitles.com/api/v1

	mu         sync.Mutex
	token      string
	tokenAt    time.Time
	pauseUntil time.Time
}

func (o *OpenSubtitles) Name() string { return "OpenSubtitles.com" }

func (o *OpenSubtitles) base() string {
	if o.Base != "" {
		return o.Base
	}
	return "https://api.opensubtitles.com/api/v1"
}

func (o *OpenSubtitles) headers() map[string]string {
	h := map[string]string{"Api-Key": o.Key, "Accept": "application/json"}
	o.mu.Lock()
	if o.token != "" {
		h["Authorization"] = "Bearer " + o.token
	}
	o.mu.Unlock()
	return h
}

func (o *OpenSubtitles) Search(ctx context.Context, q Query, l lang.Language) ([]Candidate, error) {
	v := url.Values{"languages": {l.Code1}}
	if q.IsEpisode() {
		v.Set("parent_imdb_id", imdbNumber(q.IMDbID))
		v.Set("season_number", strconv.Itoa(q.Season))
		v.Set("episode_number", strconv.Itoa(q.Episode))
	} else {
		v.Set("imdb_id", imdbNumber(q.IMDbID))
	}
	body, status, err := get(ctx, o.base()+"/subtitles?"+v.Encode(), o.headers())
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, httpErr("OpenSubtitles", status)
	}
	var doc struct {
		Data []struct {
			ID         string `json:"id"`
			Attributes struct {
				Language      string `json:"language"`
				DownloadCount int    `json:"download_count"`
				Release       string `json:"release"`
				HI            bool   `json:"hearing_impaired"`
				ForeignOnly   bool   `json:"foreign_parts_only"`
				AI            bool   `json:"ai_translated"`
				Machine       bool   `json:"machine_translated"`
				Files         []struct {
					FileID   int64  `json:"file_id"`
					FileName string `json:"file_name"`
				} `json:"files"`
				Feature struct {
					Season  int `json:"season_number"`
					Episode int `json:"episode_number"`
				} `json:"feature_details"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("OpenSubtitles: %w", err)
	}
	var out []Candidate
	for _, d := range doc.Data {
		a := d.Attributes
		if len(a.Files) == 0 || a.AI || a.Machine || !lang.Same(a.Language, l.Code1) {
			continue
		}
		if q.IsEpisode() && (a.Feature.Season != q.Season || a.Feature.Episode != q.Episode) {
			continue
		}
		fileID := a.Files[0].FileID
		rel := a.Release
		if rel == "" {
			rel = a.Files[0].FileName
		}
		out = append(out, Candidate{Provider: o.Name(), ID: strconv.FormatInt(fileID, 10), Lang: l, Release: rel,
			HI: a.HI, Forced: a.ForeignOnly, Downloads: a.DownloadCount,
			fetch: func(ctx context.Context) ([]byte, error) { return o.download(ctx, fileID) }})
	}
	return out, nil
}

func (o *OpenSubtitles) login(ctx context.Context) {
	if o.Username == "" || o.Password == "" {
		return
	}
	o.mu.Lock()
	fresh := o.token != "" && time.Since(o.tokenAt) < 12*time.Hour
	o.mu.Unlock()
	if fresh {
		return
	}
	body, _ := json.Marshal(map[string]string{"username": o.Username, "password": o.Password})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.base()+"/login", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Api-Key", o.Key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	raw, status, err := do(req)
	if err != nil || status != http.StatusOK {
		return // a failed login only means the anonymous quota
	}
	var res struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(raw, &res) == nil && res.Token != "" {
		o.mu.Lock()
		o.token, o.tokenAt = res.Token, time.Now()
		o.mu.Unlock()
	}
}

func (o *OpenSubtitles) download(ctx context.Context, fileID int64) ([]byte, error) {
	o.mu.Lock()
	paused := time.Now().Before(o.pauseUntil)
	o.mu.Unlock()
	if paused {
		return nil, errQuota
	}
	o.login(ctx)
	body, _ := json.Marshal(map[string]int64{"file_id": fileID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.base()+"/download", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Content-Type", "application/json")
	for k, v := range o.headers() {
		req.Header.Set(k, v)
	}
	raw, status, err := do(req)
	if err != nil {
		return nil, err
	}
	var res struct {
		Link      string    `json:"link"`
		Remaining int       `json:"remaining"`
		Reset     time.Time `json:"reset_time_utc"`
		Message   string    `json:"message"`
	}
	_ = json.Unmarshal(raw, &res)
	if status == http.StatusNotAcceptable || (status == http.StatusOK && res.Link == "" && res.Remaining <= 0) {
		o.mu.Lock()
		o.pauseUntil = res.Reset
		if !o.pauseUntil.After(time.Now()) {
			o.pauseUntil = time.Now().Add(6 * time.Hour)
		}
		o.mu.Unlock()
		return nil, errQuota
	}
	if status != http.StatusOK || res.Link == "" {
		return nil, httpErr("OpenSubtitles download", status)
	}
	data, status, err := get(ctx, res.Link, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, httpErr("OpenSubtitles download", status)
	}
	return data, nil
}
