package webui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/zab1996/clyde-instant/internal/logbuf"
)

func (s *Server) logPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "log", map[string]any{"Records": s.App.Records()})
}

type reasonGroup struct {
	Reason string
	Titles []string
}

func (s *Server) logDetailPage(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	rec, ok := s.App.Record(id)
	if !ok {
		back(w, r, prefix+"/log", "That resolve is no longer in the log")
		return
	}
	idx := map[string]int{}
	var groups []reasonGroup
	for _, rj := range rec.Rejected {
		key := rj.Reason
		// Group by reason kind: "Title similarity too low (best=0.42 ..." -> "Title similarity too low".
		if i := strings.IndexAny(key, "(:"); i > 0 {
			key = strings.TrimSpace(key[:i])
		}
		i, seen := idx[key]
		if !seen {
			i = len(groups)
			idx[key] = i
			groups = append(groups, reasonGroup{Reason: key})
		}
		groups[i].Titles = append(groups[i].Titles, rj.Title+"  —  "+rj.Reason)
	}
	sort.SliceStable(groups, func(a, b int) bool { return len(groups[a].Titles) > len(groups[b].Titles) })
	s.render(w, r, "log_detail", map[string]any{"R": rec, "Groups": groups})
}

// pinRelease pins (or with an empty release, unpins) a release to the
// record's title.
func (s *Server) pinRelease(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.Atoi(r.PathValue("id"))
	rec, ok := s.App.Record(id)
	page := fmt.Sprintf("%s/log/%d", prefix, id)
	if !ok {
		back(w, r, prefix+"/log", "That resolve is no longer in the log")
		return
	}
	rel := r.FormValue("release")
	if err := s.App.Pin(rec.Key, rel); err != nil {
		back(w, r, page, "Could not save: "+err.Error())
		return
	}
	msg := "Pinned: played first for this title from now on (when your Version keeps it)"
	if rel == "" {
		msg = "Unpinned"
	}
	back(w, r, page, msg)
}

// logsPage shows the recent log; ?format=json&after=N polls for new lines,
// ?download=1 saves it as text.
// PageLines is how many of the latest lines the Logs page shows (Download
// and Share logs send all the ring keeps).
const PageLines = 5000

func (s *Server) logsPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if s.Logs == nil {
		s.render(w, r, "logs", map[string]any{})
		return
	}
	after, _ := strconv.Atoi(q.Get("after"))
	level := q.Get("level")
	if level == "" {
		level = "info"
	}
	switch {
	case q.Get("download") == "1":
		s.logsDownload(w, r, true)
	case q.Get("format") == "json":
		lines, last := s.Logs.Query(after, level, q.Get("q"), PageLines)
		if lines == nil {
			lines = []logbuf.Line{}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(map[string]any{"lines": lines, "last": last})
	default:
		s.render(w, r, "logs", map[string]any{"Level": level, "Query": q.Get("q")})
	}
}
