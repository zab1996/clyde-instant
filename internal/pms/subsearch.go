package pms

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/lang"
)

// Plex's own subtitle search ("Search for subtitles" / Find Subs in the
// player): GET /library/metadata/{id}/subtitles?language=en&hearingImpaired=0
// lists subtitles found for the title, PUT ...?key=<a result's key>
// downloads one and turns it on. Before, both were 404 and the apps showed
// an error.

// SubtitleOffer is one subtitle search result (SearchSubtitles).
type SubtitleOffer struct {
	ID       string // the app's own name for it, given back to PickSubtitle
	Provider string
	Release  string // what the provider says it was made for
	Language string // two-letter code
	HI       bool
	Forced   bool
	Score    float64
}

// offerRef is a search result listed to a viewer, by the number its key
// carries.
type offerRef struct {
	item   int
	viewer int64
	id     string
	lang   string
	hi     bool
	at     time.Time
}

const (
	// offerBase numbers results apart from stream ids (item*100+n); a
	// result is only ever named back in a PUT.
	offerBase = 1 << 50
	maxOffers = 2000
	offerLife = time.Hour
	// pickWait bounds how long a details or decision request waits for a
	// picked subtitle still downloading, so it lists it.
	pickWait = 20 * time.Second
	// pickTime bounds the download of a picked subtitle.
	pickTime = 2 * time.Minute
)

// searchLevel reads Plex's hearingImpaired/forced options: 0 prefer
// without, 1 prefer with, 2 only with, 3 only without.
func searchLevel(v string) int {
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 3 {
		return 0
	}
	return n
}

func keepOffer(level int, has bool) bool {
	switch level {
	case 2:
		return has
	case 3:
		return !has
	}
	return true
}

func preferOffer(level int, has bool) bool {
	if level == 1 {
		return has
	}
	return !has
}

// subtitleSearch is GET /library/metadata/{id}/subtitles. Nothing found, or
// no search set up, is an empty list: the app then says none were found.
func (s *Server) subtitleSearch(w http.ResponseWriter, r *http.Request) {
	m := s.movieByPath(w, r)
	if m == nil {
		return
	}
	q := r.URL.Query()
	code := q.Get("language")
	if code == "" {
		if want := s.subLanguages(); len(want) > 0 {
			code = want[0]
		}
	}
	l, ok := lang.Find(code)
	c := Container()
	if !ok || s.SearchSubtitles == nil {
		writeNode(w, r, c)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	offers := s.SearchSubtitles(ctx, m, l.Code1)
	hi, forced := searchLevel(q.Get("hearingImpaired")), searchLevel(q.Get("forced"))
	var preferred, rest []*Node
	for _, o := range offers {
		if !keepOffer(hi, o.HI) || !keepOffer(forced, o.Forced) {
			continue
		}
		n := s.offerNode(r.Context(), m, o, l)
		if preferOffer(hi, o.HI) && preferOffer(forced, o.Forced) {
			preferred = append(preferred, n)
		} else {
			rest = append(rest, n)
		}
	}
	slog.Info("subtitle search", "title", m.DisplayTitle(), "lang", l.Code1, "found", len(preferred)+len(rest))
	writeNode(w, r, c.Add(append(preferred, rest...)...))
}

// offerNode lists one result as PMS does: a subtitle stream whose key the
// app sends back in a PUT to pick it.
func (s *Server) offerNode(ctx context.Context, m *catalog.Movie, o SubtitleOffer, l lang.Language) *Node {
	s.mu.Lock()
	if s.offers == nil || len(s.offers) >= maxOffers {
		s.offers = map[int]offerRef{}
	}
	s.offerSeq++
	id := offerBase + s.offerSeq
	s.offers[id] = offerRef{item: m.ID, viewer: viewer(ctx), id: o.ID, lang: o.Language, hi: o.HI, at: time.Now()}
	s.mu.Unlock()
	display := l.Name
	if o.HI {
		display += " SDH"
	}
	if o.Forced {
		display += " (Forced)"
	}
	title := o.Release
	if title == "" {
		title = o.Provider
	}
	n := N("Stream", "Stream", A("id", id), A("streamType", 3), A("codec", "srt"), A("format", "srt"),
		A("key", "/library/streams/"+strconv.Itoa(id)), A("languageCode", l.Code2), A("language", l.Name),
		A("languageTag", l.Code1), A("title", title), A("displayTitle", display),
		A("extendedDisplayTitle", display+" · "+o.Provider), A("providerTitle", o.Provider),
		A("score", strconv.Itoa(int(o.Score))), A("transient", 1))
	if o.HI {
		n.Set("hearingImpaired", true)
	}
	if o.Forced {
		n.Set("forced", true)
	}
	return n
}

// subtitlePick is PUT /library/metadata/{id}/subtitles?key=: the viewer
// picked a search result. It is answered at once, as PMS does (Plex Web
// waits for the "activity ended" notice); requests for the title meanwhile
// wait for the download (waitSubPick), then list it turned on.
func (s *Server) subtitlePick(w http.ResponseWriter, r *http.Request) {
	m := s.movieByPath(w, r)
	if m == nil {
		return
	}
	if !r.URL.Query().Has("key") {
		s.subtitleSearch(w, r)
		return
	}
	raw, found := strings.CutPrefix(r.URL.Query().Get("key"), "/library/streams/")
	id, err := strconv.Atoi(raw)
	if !found || err != nil {
		http.Error(w, "bad key", http.StatusBadRequest)
		return
	}
	who := viewer(r.Context())
	s.mu.Lock()
	ref, ok := s.offers[id]
	s.mu.Unlock()
	if !ok || ref.item != m.ID || ref.viewer != who || time.Since(ref.at) > offerLife || s.PickSubtitle == nil {
		http.NotFound(w, r)
		return
	}
	ck := choiceKey{who, m.ID}
	done := make(chan struct{})
	s.mu.Lock()
	if s.subPicks == nil {
		s.subPicks = map[choiceKey]chan struct{}{}
	}
	s.subPicks[ck] = done
	s.mu.Unlock()
	activity := newActivityID()
	w.Header().Set("X-Plex-Activity", activity)
	w.WriteHeader(http.StatusOK)
	s.notifier.send(activityNotice(who, activity, "started", 0))
	go func() {
		defer func() {
			s.mu.Lock()
			if s.subPicks[ck] == done {
				delete(s.subPicks, ck)
			}
			s.mu.Unlock()
			close(done)
			// Plex Web matches the notice against the id it read from
			// the answer: not before it has read it.
			time.Sleep(time.Second)
			s.notifier.send(activityNotice(who, activity, "ended", 100))
		}()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), pickTime)
		defer cancel()
		if err := s.PickSubtitle(ctx, m, ref.id); err != nil {
			slog.Warn("picked subtitle could not be downloaded", "title", m.DisplayTitle(), "lang", ref.lang, "err", err)
			return
		}
		s.mu.Lock()
		if s.subChoices == nil || len(s.subChoices) >= maxChoices {
			s.subChoices = map[choiceKey]trackPick{}
		}
		s.subChoices[ck] = trackPick{lang: ref.lang, external: true, hi: ref.hi, codec: "srt"}
		s.mu.Unlock()
		slog.Info("picked subtitle ready", "title", m.DisplayTitle(), "lang", ref.lang)
	}()
}

// waitSubPick waits, up to pickWait, for a subtitle the viewer picked from
// the search for m that is still downloading.
func (s *Server) waitSubPick(ctx context.Context, m *catalog.Movie) {
	s.mu.Lock()
	done := s.subPicks[choiceKey{viewer(ctx), m.ID}]
	s.mu.Unlock()
	if done == nil {
		return
	}
	t := time.NewTimer(pickWait)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	case <-ctx.Done():
	}
}

func (s *Server) subLanguages() []string {
	if s.SubtitleLanguages == nil {
		return nil
	}
	return s.SubtitleLanguages()
}

func newActivityID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// activityNotice is PMS's subtitle.download ActivityNotification.
func activityNotice(userID int64, uuid, event string, progress int) notice {
	item := map[string]any{
		"event": event, "uuid": uuid,
		"Activity": map[string]any{"uuid": uuid, "type": "subtitle.download", "cancellable": false,
			"userID": userID, "title": "Downloading subtitles", "subtitle": "", "progress": progress},
	}
	ws, _ := json.Marshal(map[string]any{"NotificationContainer": map[string]any{
		"type": "activity", "size": 1, "ActivityNotification": []any{item},
	}})
	sse, _ := json.Marshal(map[string]any{"ActivityNotification": item})
	return notice{kind: "activity", userID: userID, ws: ws, sse: sse}
}

// maxUploadBytes bounds an uploaded subtitle.
const maxUploadBytes = 16 << 20

// subtitleUpload is POST /library/metadata/{id}/subtitles?title=&format=
// with the file as the body: Plex Web's Upload Subtitles. As PMS answers
// (Ether's measurements): an empty body is 406, a title without an
// extension 500, a format it does not take 400. The owner only; the
// subtitle is turned on for them.
func (s *Server) subtitleUpload(w http.ResponseWriter, r *http.Request) {
	m := s.movieByPath(w, r)
	if m == nil {
		return
	}
	who := viewer(r.Context())
	if !s.isOwner(r.Context(), who) {
		http.Error(w, "only the owner can upload subtitles", http.StatusForbidden)
		return
	}
	if s.UploadSubtitle == nil {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxUploadBytes+1))
	switch {
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case len(body) == 0:
		w.WriteHeader(http.StatusNotAcceptable)
		return
	case len(body) > maxUploadBytes:
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	q := r.URL.Query()
	name := strings.TrimSpace(q.Get("title"))
	if name == "" || !strings.Contains(name, ".") {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	switch strings.ToLower(q.Get("format")) {
	case "srt", "ass", "ssa", "txt", "":
	default:
		http.Error(w, "subtitle format not taken", http.StatusBadRequest)
		return
	}
	code := uploadLanguage(q.Get("language"), name, s.subLanguages())
	if err := s.UploadSubtitle(r.Context(), m, code, name, body); err != nil {
		slog.Warn("subtitle upload failed", "title", m.DisplayTitle(), "file", name, "err", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	if s.subChoices == nil || len(s.subChoices) >= maxChoices {
		s.subChoices = map[choiceKey]trackPick{}
	}
	s.subChoices[choiceKey{who, m.ID}] = trackPick{lang: code, external: true, codec: "srt", title: "Uploaded"}
	s.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

// uploadLanguage is an uploaded subtitle's language: the one the request
// names, else one in the file name (Film.2020.es.srt, Film.Spanish.srt),
// else the first the settings want, else English.
func uploadLanguage(asked, name string, wanted []string) string {
	if l, ok := lang.Find(asked); ok {
		return l.Code1
	}
	parts := strings.FieldsFunc(strings.TrimSuffix(name, filepath.Ext(name)), func(c rune) bool {
		return c == '.' || c == '_' || c == ' ' || c == '-' || c == '[' || c == ']' || c == '(' || c == ')'
	})
	for i := len(parts) - 1; i >= 1 && i >= len(parts)-2; i-- { // the title's own words are not a language
		if l, ok := lang.Find(parts[i]); ok {
			return l.Code1
		}
	}
	for _, w := range wanted {
		if l, ok := lang.Find(w); ok {
			return l.Code1
		}
	}
	return "en"
}

// deleteSubtitle is DELETE /library/streams/{id}: the owner removes a
// downloaded or uploaded subtitle. The file's own tracks cannot be (403).
func (s *Server) deleteSubtitle(w http.ResponseWriter, r *http.Request) {
	raw, _, _ := strings.Cut(r.PathValue("id"), ".")
	id, err := strconv.Atoi(raw)
	if err != nil {
		http.Error(w, "bad stream id", http.StatusBadRequest)
		return
	}
	if id%100 < sidecarBase {
		http.Error(w, "the file's own tracks cannot be deleted", http.StatusForbidden)
		return
	}
	who := viewer(r.Context())
	if !s.isOwner(r.Context(), who) {
		http.Error(w, "only the owner can delete subtitles", http.StatusForbidden)
		return
	}
	m := s.item(r.Context(), id/100)
	k := id%100 - sidecarBase
	if m == nil || s.DeleteSubtitle == nil || k >= len(m.Sidecars()) || m.Sidecars()[k].Pending {
		http.NotFound(w, r)
		return
	}
	sc := m.Sidecars()[k]
	if err := s.DeleteSubtitle(r.Context(), m, sc.Path); err != nil {
		slog.Warn("subtitle could not be deleted", "title", m.DisplayTitle(), "lang", sc.Language, "err", err)
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	if p, ok := s.subChoices[choiceKey{who, m.ID}]; ok && p.external && sameLanguage(p.lang, sc.Language) {
		delete(s.subChoices, choiceKey{who, m.ID}) // back to what the settings turn on
	}
	s.mu.Unlock()
	slog.Info("subtitle deleted", "title", m.DisplayTitle(), "lang", sc.Language)
	w.WriteHeader(http.StatusOK)
}
