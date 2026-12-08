package webui

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/zab1996/clyde-instant/internal/rank"
	"github.com/zab1996/clyde-instant/internal/resolve"
)

type versionRow struct {
	Name, Summary string
	Active        bool     // everyone's
	People        []string // who has it as their own
	Chips         []chip
}

// chip is one rule of a Version shown on its card; Kind colours it
// ("k" key rule, "in"/"out" filters).
type chip struct{ Text, Kind string }

func versionChips(v rank.Version) []chip {
	res := v.String("max_resolution", "2160p")
	rule := map[string]string{"<=": "up to ", "==": "", ">=": "at least "}[v.String("resolution_wanted", "<=")]
	out := []chip{{rule + res, "k"}}
	if v.Bool("enable_hdr", false) {
		out = append(out, chip{"HDR", "k"})
	} else {
		out = append(out, chip{"no HDR", ""})
	}
	minS, maxS := v.Float("min_size_gb", 0.01), v.FloatOrInf("max_size_gb")
	if math.IsInf(maxS, 1) {
		if minS > 0.01 {
			out = append(out, chip{fmt.Sprintf("≥ %g GB", minS), ""})
		}
	} else {
		out = append(out, chip{fmt.Sprintf("%g–%g GB", minS, maxS), ""})
	}
	if maxB := v.FloatOrInf("max_bitrate_mbps"); !math.IsInf(maxB, 1) {
		out = append(out, chip{fmt.Sprintf("≤ %g Mbps", maxB), ""})
	}
	if l := v.String("language_code", ""); l != "" {
		out = append(out, chip{"audio " + l, ""})
	}
	if n := len(v.FilterPatterns("filter_in")); n > 0 {
		out = append(out, chip{fmt.Sprintf("must match %d", n), "in"})
	}
	if n := len(v.FilterPatterns("filter_out")); n > 0 {
		out = append(out, chip{fmt.Sprintf("%d filtered out", n), "out"})
	}
	if n := len(v.WeightedPatterns("preferred_filter_in")); n > 0 {
		out = append(out, chip{fmt.Sprintf("%d preferred", n), "in"})
	}
	if n := len(v.WeightedPatterns("preferred_filter_out")); n > 0 {
		out = append(out, chip{fmt.Sprintf("%d penalised", n), "out"})
	}
	if v.Bool("enable_scraper_priorities", false) {
		out = append(out, chip{"scraper priorities", ""})
	}
	if fb := resolve.FallbackOf(v); fb != "" {
		out = append(out, chip{"falls back to " + fb, ""})
	}
	return out
}

func (s *Server) versionRows(ctx context.Context) []versionRow {
	versions, active := s.App.Versions()
	people := map[string][]string{}
	if own := s.Config.Get().UserVersions; len(own) > 0 {
		for _, v := range s.rowViewers(ctx) {
			if name := own[v.ID]; name != "" {
				people[name] = append(people[name], v.Name)
			}
		}
	}
	var names []string
	for n := range versions {
		names = append(names, n)
	}
	sort.Strings(names)
	var rows []versionRow
	for _, n := range names {
		rows = append(rows, versionRow{n, summary(versions[n]), n == active, people[n], versionChips(versions[n])})
	}
	return rows
}

func (s *Server) versionsPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "versions", map[string]any{"Rows": s.versionRows(r.Context()), "Return": prefix + "/versions"})
}

// versionsReturn is where a Versions action goes back to: the Versions page
// or the setup wizard's Versions step.
func versionsReturn(r *http.Request) string {
	if ret := r.FormValue("return"); strings.HasPrefix(ret, prefix+"/setup") {
		return ret
	}
	return prefix + "/versions"
}

func summary(v rank.Version) string {
	parts := []string{v.String("resolution_wanted", "<=") + " " + v.String("max_resolution", "2160p")}
	if v.Bool("enable_hdr", false) {
		parts = append(parts, "HDR")
	}
	minS, maxS := v.Float("min_size_gb", 0.01), v.FloatOrInf("max_size_gb")
	if math.IsInf(maxS, 1) {
		parts = append(parts, fmt.Sprintf("≥ %g GB", minS))
	} else {
		parts = append(parts, fmt.Sprintf("%g–%g GB", minS, maxS))
	}
	if n := len(v.FilterPatterns("filter_out")); n > 0 {
		parts = append(parts, fmt.Sprintf("%d filter-out", n))
	}
	if l := v.String("language_code", ""); l != "" {
		parts = append(parts, l)
	}
	return strings.Join(parts, " · ")
}

func (s *Server) versionsAction(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")
	versions, _ := s.App.Versions()
	switch r.FormValue("action") {
	case "activate":
		if err := s.App.SetActiveVersion(name); err != nil {
			back(w, r, versionsReturn(r), err.Error())
			return
		}
		back(w, r, versionsReturn(r), "Everyone now plays with "+name)
	case "delete":
		if err := s.App.DeleteVersion(name); err != nil {
			back(w, r, versionsReturn(r), err.Error())
			return
		}
		back(w, r, versionsReturn(r), "Deleted "+name)
	case "duplicate":
		v, ok := versions[name]
		if !ok {
			back(w, r, versionsReturn(r), "No such Version")
			return
		}
		copyName := name + " copy"
		for i := 2; versions[copyName] != nil; i++ {
			copyName = fmt.Sprintf("%s copy %d", name, i)
		}
		c := rank.Version{}
		for k, x := range v {
			c[k] = x
		}
		if err := s.App.SaveVersion(copyName, c); err != nil {
			back(w, r, versionsReturn(r), err.Error())
			return
		}
		http.Redirect(w, r, prefix+"/versions/edit?name="+url.QueryEscape(copyName), http.StatusSeeOther)
	default:
		back(w, r, versionsReturn(r), "Unknown action")
	}
}

type formField struct {
	field
	Value   string
	Checked bool
	Rows    []patternRow // filters: one row each
	Sources []sourceOption
}

// patternRow is one filter in the editor.
type patternRow struct {
	Pattern, Source, Weight string
}

// sourceOption is where a filter can apply.
type sourceOption struct{ Value, Label string }

// debridNames are the debrid accounts by source value.
var debridNames = map[string]string{"realdebrid": "Real-Debrid", "torbox": "TorBox", "alldebrid": "AllDebrid",
	"premiumize": "Premiumize", "debridlink": "Debrid-Link"}

// filterSources are the choices of where a filter applies: everywhere, any
// debrid account, each account that is set up, Usenet. A source a filter
// already has stays offered even when its account is gone.
func (s *Server) filterSources(rows []patternRow) []sourceOption {
	out := []sourceOption{{"both", "Everywhere"}, {"debrid", "Any debrid account"}}
	have := map[string]bool{}
	for k, set := range s.App.Keys() {
		have[k] = set
	}
	for _, r := range rows {
		if debridNames[r.Source] != "" {
			have[r.Source] = true
		}
	}
	for _, k := range []string{"realdebrid", "torbox", "alldebrid", "premiumize", "debridlink"} {
		if have[k] {
			out = append(out, sourceOption{k, debridNames[k] + " only"})
		}
	}
	return append(out, sourceOption{"nzb", "Usenet only"})
}

func (s *Server) versionEditPage(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	versions, _ := s.App.Versions()
	v, ok := versions[name]
	if !ok {
		back(w, r, prefix+"/versions", "No such Version")
		return
	}
	var groups []string
	byGroup := map[string][]formField{}
	others := []string{"None"}
	for n := range versions {
		if n != name {
			others = append(others, n)
		}
	}
	sort.Strings(others[1:])
	for _, f := range versionFields {
		if f.Key == "fallback_version" {
			f.Options = others
		}
		ff := formField{field: f}
		switch f.Kind {
		case kindBool:
			ff.Checked = v.Bool(f.Key, false)
		case kindNumber:
			if x := v.FloatOrInf(f.Key); !math.IsInf(x, 1) {
				ff.Value = strconv.FormatFloat(x, 'f', -1, 64)
			}
		case kindPatterns:
			for _, p := range v.FilterPatterns(f.Key) {
				src := p.Source
				if src == "" {
					src = "both"
				}
				ff.Rows = append(ff.Rows, patternRow{Pattern: p.Pattern, Source: src})
			}
			ff.Sources = s.filterSources(ff.Rows)
		case kindWeightedPatterns:
			for _, p := range v.WeightedPatterns(f.Key) {
				ff.Rows = append(ff.Rows, patternRow{Pattern: p.Pattern, Weight: strconv.FormatFloat(p.Weight, 'f', -1, 64)})
			}
		default:
			ff.Value = v.String(f.Key, "")
		}
		if _, seen := byGroup[f.Group]; !seen {
			groups = append(groups, f.Group)
		}
		byGroup[f.Group] = append(byGroup[f.Group], ff)
	}
	type group struct {
		Name, Help string
		Fields     []formField
	}
	var gs []group
	for _, g := range groups {
		gs = append(gs, group{g, groupHelp[g], byGroup[g]})
	}
	_, active := s.App.Versions()
	s.render(w, r, "version_edit", map[string]any{"Name": name, "Groups": gs, "Active": name == active, "Chips": versionChips(v),
		"Priorities": s.priorityGroups(v), "UsePriorities": v.Bool("enable_scraper_priorities", false)})
}

// priorityRow is a scraper or indexer in the Version editor.
type priorityRow struct {
	Field, Name string
	Points      int
	Enabled     bool
}

type priorityGroup struct {
	Title string
	Rows  []priorityRow
}

// priorityGroups lists the owner's own scrapers and indexers, whatever they
// are called, with the points v gives them.
func (s *Server) priorityGroups(v rank.Version) []priorityGroup {
	c := s.Config.Get()
	torrents, usenet := priorityGroup{Title: "Torrent scrapers"}, priorityGroup{Title: "Usenet indexers"}
	for _, x := range c.ScraperList() {
		torrents.Rows = append(torrents.Rows, priorityRow{"priority_s_" + x.ID, x.Name, int(resolve.Priority(v, x.Name)), x.Enabled})
	}
	for _, x := range c.Indexers {
		usenet.Rows = append(usenet.Rows, priorityRow{"priority_i_" + x.ID, x.Name, int(resolve.Priority(v, x.Name)), x.Enabled})
	}
	var out []priorityGroup
	for _, g := range []priorityGroup{torrents, usenet} {
		if len(g.Rows) > 0 {
			out = append(out, g)
		}
	}
	return out
}

func (s *Server) versionSave(w http.ResponseWriter, r *http.Request) {
	name := r.FormValue("name")
	newName := strings.TrimSpace(r.FormValue("new_name"))
	versions, _ := s.App.Versions()
	old, ok := versions[name]
	if !ok {
		back(w, r, prefix+"/versions", "No such Version")
		return
	}
	v := rank.Version{}
	for k, x := range old { // keep fields the editor does not show
		v[k] = x
	}
	for _, f := range versionFields {
		raw := r.FormValue(f.Key)
		switch f.Kind {
		case kindBool:
			v[f.Key] = raw == "on"
		case kindNumber:
			if strings.TrimSpace(raw) == "" {
				v[f.Key] = nil
				continue
			}
			x, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
			if err != nil {
				back(w, r, prefix+"/versions/edit?name="+url.QueryEscape(name), f.Label+" is not a number")
				return
			}
			v[f.Key] = x
		case kindPatterns:
			// Rows post as parallel lists: <key>_pattern and <key>_source.
			pats, srcs := r.Form[f.Key+"_pattern"], r.Form[f.Key+"_source"]
			var list []any
			for i, pat := range pats {
				if pat = strings.TrimSpace(pat); pat == "" {
					continue
				}
				src := "both"
				if i < len(srcs) && patternSources[srcs[i]] {
					src = srcs[i]
				}
				list = append(list, map[string]any{"pattern": pat, "source": src})
			}
			v[f.Key] = list
		case kindWeightedPatterns:
			pats, wts := r.Form[f.Key+"_pattern"], r.Form[f.Key+"_weight"]
			var list []any
			for i, pat := range pats {
				if pat = strings.TrimSpace(pat); pat == "" {
					continue
				}
				wt := 0.0
				if i < len(wts) {
					wt, _ = strconv.ParseFloat(strings.TrimSpace(wts[i]), 64)
				}
				list = append(list, []any{pat, wt})
			}
			v[f.Key] = list
		default:
			v[f.Key] = strings.TrimSpace(raw)
		}
	}
	points := map[string]float64{}
	for _, g := range s.priorityGroups(v) {
		for _, x := range g.Rows {
			if !r.Form.Has(x.Field) {
				continue // added while the page was open
			}
			raw := strings.TrimSpace(r.FormValue(x.Field))
			if raw == "" {
				raw = "0"
			}
			p, err := strconv.Atoi(raw)
			if err != nil {
				back(w, r, prefix+"/versions/edit?name="+url.QueryEscape(name), "The priority of "+x.Name+" is not a whole number")
				return
			}
			points[x.Name] = float64(p)
		}
	}
	if len(points) > 0 {
		resolve.SetPriorities(v, points)
		v["enable_scraper_priorities"] = r.FormValue("enable_scraper_priorities") == "on"
	}
	target, err := name, error(nil)
	if newName != "" && newName != name {
		target = newName
		err = s.App.RenameVersion(name, newName, v)
	} else {
		err = s.App.SaveVersion(name, v)
	}
	if err != nil {
		back(w, r, prefix+"/versions/edit?name="+url.QueryEscape(name), err.Error())
		return
	}
	back(w, r, prefix+"/versions", "Saved "+target)
}

// patternSources are where a filter may apply: both (everywhere), debrid,
// nzb, or one debrid account.
var patternSources = map[string]bool{"both": true, "debrid": true, "nzb": true,
	"realdebrid": true, "torbox": true, "alldebrid": true, "premiumize": true, "debridlink": true}
