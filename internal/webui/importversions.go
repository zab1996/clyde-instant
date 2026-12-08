package webui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/zab1996/clyde-instant/internal/rank"
)

// parseClydeVersions reads Versions from what Clyde gives you: its Export
// file ({"versions": {...}}), its whole config.json ({"Scraping":
// {"versions": {...}}}, nothing else in it is read), or a bare map of name
// to Version.
func parseClydeVersions(raw []byte) (map[string]rank.Version, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, errors.New("not a JSON file")
	}
	pick := func(m map[string]json.RawMessage) (map[string]rank.Version, bool) {
		vs, ok := m["versions"]
		if !ok {
			return nil, false
		}
		var out map[string]rank.Version
		if json.Unmarshal(vs, &out) != nil {
			return nil, false
		}
		return out, true
	}
	if out, ok := pick(doc); ok {
		return clean(out)
	}
	if sc, ok := doc["Scraping"]; ok {
		var scraping map[string]json.RawMessage
		if json.Unmarshal(sc, &scraping) == nil {
			if out, ok := pick(scraping); ok {
				return clean(out)
			}
		}
	}
	// A bare map: every value must look like a Version.
	out := map[string]rank.Version{}
	for name, v := range doc {
		var ver rank.Version
		if json.Unmarshal(v, &ver) != nil || ver["max_resolution"] == nil && ver["resolution_wanted"] == nil {
			return nil, errors.New("no Versions found: use Clyde's Versions export, or its config.json")
		}
		out[name] = ver
	}
	return clean(out)
}

func clean(in map[string]rank.Version) (map[string]rank.Version, error) {
	out := map[string]rank.Version{}
	for name, v := range in {
		if name = strings.TrimSpace(name); name != "" && v != nil {
			out[name] = v
		}
	}
	if len(out) == 0 {
		return nil, errors.New("the file has no Versions")
	}
	return out, nil
}

// versionsImport takes an uploaded or pasted Clyde Versions file. "replace"
// removes the Versions not in the file (the active one is kept if the file
// has none of that name); otherwise Versions are added or replaced by name.
func (s *Server) versionsImport(w http.ResponseWriter, r *http.Request) {
	ret := prefix + "/versions"
	if err := r.ParseMultipartForm(8 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		back(w, r, ret, "Not imported: "+err.Error())
		return
	}
	var raw []byte
	if f, _, err := r.FormFile("file"); err == nil {
		raw, _ = io.ReadAll(io.LimitReader(f, 8<<20))
		f.Close()
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = []byte(r.FormValue("json"))
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		back(w, r, ret, "Not imported: choose Clyde's Versions export (or config.json), or paste it")
		return
	}
	vs, err := parseClydeVersions(raw)
	if err != nil {
		back(w, r, ret, "Not imported: "+err.Error())
		return
	}
	existing, active := s.App.Versions()
	names := make([]string, 0, len(vs))
	for n := range vs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := s.App.SaveVersion(n, vs[n]); err != nil {
			back(w, r, ret, "Not imported: "+err.Error())
			return
		}
	}
	removed := 0
	if r.FormValue("mode") == "replace" {
		if _, ok := vs[active]; !ok {
			if err := s.App.SetActiveVersion(names[0]); err == nil {
				active = names[0]
			}
		}
		for n := range existing {
			if _, ok := vs[n]; !ok && n != active {
				if s.App.DeleteVersion(n) == nil {
					removed++
				}
			}
		}
	}
	msg := fmt.Sprintf("Imported %d Version(s) from Clyde: %s", len(names), strings.Join(names, ", "))
	if removed > 0 {
		msg += fmt.Sprintf("; removed %d not in the file", removed)
	}
	back(w, r, ret, msg)
}
