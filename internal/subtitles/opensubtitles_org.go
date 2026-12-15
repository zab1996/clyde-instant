package subtitles

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/lang"
)

// OpenSubtitlesOrg is opensubtitles.org's XML-RPC API, the one that takes a
// plain login with no API key. Signed out it only hands out a notice asking
// to become a VIP member, so a login is required.
type OpenSubtitlesOrg struct {
	Username, Password string
	URL                string // default https://api.opensubtitles.org/xml-rpc

	mu      sync.Mutex
	token   string
	tokenAt time.Time
	pause   time.Time
	vipOnly bool // the pause is for a "become VIP" notice
}

func (o *OpenSubtitlesOrg) Name() string { return "OpenSubtitles" }

func (o *OpenSubtitlesOrg) url() string {
	if o.URL != "" {
		return o.URL
	}
	return "https://api.opensubtitles.org/xml-rpc"
}

// orgTokenTTL: a session lasts 15 minutes after its last use.
const orgTokenTTL = 10 * time.Minute

func status(v any) (map[string]any, string) {
	m, _ := v.(map[string]any)
	return m, str(m, "status")
}

// session signs in when needed.
func (o *OpenSubtitlesOrg) session(ctx context.Context) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.token != "" && time.Since(o.tokenAt) < orgTokenTTL {
		o.tokenAt = time.Now()
		return o.token, nil
	}
	if o.Username == "" {
		return "", errors.New("OpenSubtitles needs a login")
	}
	v, err := xrpcCall(ctx, o.url(), "LogIn", o.Username, o.Password, "en", userAgent)
	if err != nil {
		return "", err
	}
	m, st := status(v)
	if !strings.HasPrefix(st, "200") || str(m, "token") == "" {
		return "", fmt.Errorf("OpenSubtitles refused the login (%s): an opensubtitles.com account may need its own opensubtitles.org login", st)
	}
	o.token, o.tokenAt = str(m, "token"), time.Now()
	return o.token, nil
}

func (o *OpenSubtitlesOrg) call(ctx context.Context, method string, args ...any) (map[string]any, error) {
	tok, err := o.session(ctx)
	if err != nil {
		return nil, err
	}
	v, err := xrpcCall(ctx, o.url(), method, append([]any{tok}, args...)...)
	if err != nil {
		return nil, err
	}
	m, st := status(v)
	switch {
	case strings.HasPrefix(st, "200"):
		return m, nil
	case strings.HasPrefix(st, "401"): // the session ended: once more
		o.mu.Lock()
		o.token = ""
		o.mu.Unlock()
		return o.call(ctx, method, args...)
	case strings.HasPrefix(st, "407"):
		o.mu.Lock()
		o.pause, o.vipOnly = time.Now().Add(6*time.Hour), false
		o.mu.Unlock()
		return nil, errQuota
	}
	return nil, fmt.Errorf("OpenSubtitles: %s", st)
}

func (o *OpenSubtitlesOrg) Search(ctx context.Context, q Query, l lang.Language) ([]Candidate, error) {
	if q.IMDbID == "" {
		return nil, nil
	}
	crit := map[string]any{"sublanguageid": l.Code2, "imdbid": imdbNumber(q.IMDbID)}
	if q.IsEpisode() {
		crit["season"], crit["episode"] = strconv.Itoa(q.Season), strconv.Itoa(q.Episode)
	}
	m, err := o.call(ctx, "SearchSubtitles", []any{crit})
	if err != nil {
		return nil, err
	}
	list, _ := m["data"].([]any) // false when nothing was found
	var out []Candidate
	for _, x := range list {
		d, _ := x.(map[string]any)
		if d == nil || str(d, "SubFormat") != "srt" || str(d, "SubAutoTranslation") == "1" || str(d, "SubSumCD") > "1" ||
			!lang.Same(str(d, "ISO639"), l.Code1) {
			continue
		}
		if q.IsEpisode() && (str(d, "SeriesSeason") != strconv.Itoa(q.Season) || str(d, "SeriesEpisode") != strconv.Itoa(q.Episode)) {
			continue
		}
		id := str(d, "IDSubtitleFile")
		rel := strings.TrimSpace(str(d, "MovieReleaseName"))
		if rel == "" {
			rel = strings.TrimSuffix(str(d, "SubFileName"), ".srt")
		}
		n, _ := strconv.Atoi(str(d, "SubDownloadsCnt"))
		out = append(out, Candidate{Provider: o.Name(), ID: id, Lang: l, Release: rel, HI: str(d, "SubHearingImpaired") == "1",
			Forced: str(d, "SubForeignPartsOnly") == "1", Downloads: n,
			fetch:   func(ctx context.Context) ([]byte, error) { return o.download(ctx, id) },
			blocked: o.paused})
	}
	return out, nil
}

// paused reports that downloads are stopped for now (quota or VIP notice).
func (o *OpenSubtitlesOrg) paused() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return time.Now().Before(o.pause)
}

func (o *OpenSubtitlesOrg) download(ctx context.Context, id string) ([]byte, error) {
	if o.paused() {
		o.mu.Lock()
		vip := o.vipOnly
		o.mu.Unlock()
		if vip {
			return nil, ErrVIPOnly
		}
		return nil, errQuota
	}
	m, err := o.call(ctx, "DownloadSubtitles", []any{id})
	if err != nil {
		return nil, err
	}
	list, _ := m["data"].([]any)
	if len(list) == 0 {
		return nil, errXRPCShape
	}
	d, _ := list[0].(map[string]any)
	raw, ok := d["data"].([]byte)
	if !ok { // sent as a plain string
		enc, _ := d["data"].(string)
		if raw, err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(enc), "")); err != nil || enc == "" {
			return nil, errXRPCShape
		}
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	data, err := readAll(zr)
	if err == nil && len(data) < 1000 && bytes.Contains(data, []byte("osdb.link/vip")) {
		// A notice in place of the subtitle: the account may not download
		// through the API. Asking again today gives the same.
		o.mu.Lock()
		o.pause, o.vipOnly = time.Now().Add(12*time.Hour), true
		o.mu.Unlock()
		slog.Warn("opensubtitles.org sent a 'become VIP' notice instead of a subtitle: without VIP this account gets no subtitles through apps. Add SubSource or SubDL (free keys) in Settings > Subtitles. Not asked again for 12 hours")
		return nil, ErrVIPOnly
	}
	return data, err
}

// SignIn checks the login, without falling back to signed out (Test button).
func (o *OpenSubtitlesOrg) SignIn(ctx context.Context) error {
	v, err := xrpcCall(ctx, o.url(), "LogIn", o.Username, o.Password, "en", userAgent)
	if err != nil {
		return err
	}
	m, st := status(v)
	if !strings.HasPrefix(st, "200") || str(m, "token") == "" {
		return fmt.Errorf("OpenSubtitles refused the login: %s", st)
	}
	o.mu.Lock()
	o.token, o.tokenAt = str(m, "token"), time.Now()
	o.mu.Unlock()
	return nil
}
