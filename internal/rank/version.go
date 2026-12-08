package rank

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Version is one cli_debrid version: the same JSON object cli_debrid stores
// under Scraping.versions, read with the same defaults and conversions its
// Python code applies (float(x), bool(x), missing keys).
type Version map[string]any

// Float is float(version.get(key, def)); None (JSON null) also yields def
// where cli_debrid guards with "x if x is not None else def".
func (v Version) Float(key string, def float64) float64 {
	x, ok := v[key]
	if !ok || x == nil {
		return def
	}
	switch t := x.(type) {
	case float64:
		return t
	case json.Number:
		f, _ := t.Float64()
		return f
	case int:
		return float64(t)
	case bool:
		if t {
			return 1
		}
		return 0
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil {
			return def
		}
		return f
	}
	return def
}

// FloatOrInf is for max_* settings: missing, null or empty means no limit.
func (v Version) FloatOrInf(key string) float64 {
	x, ok := v[key]
	if !ok || x == nil || x == "" {
		return math.Inf(1)
	}
	return v.Float(key, math.Inf(1))
}

// Bool is Python truthiness of version.get(key, def).
func (v Version) Bool(key string, def bool) bool {
	x, ok := v[key]
	if !ok {
		return def
	}
	switch t := x.(type) {
	case nil:
		return false
	case bool:
		return t
	case float64:
		return t != 0
	case string:
		return t != ""
	}
	return true
}

func (v Version) String(key, def string) string {
	x, ok := v[key]
	if !ok || x == nil {
		return def
	}
	if s, ok := x.(string); ok {
		return s
	}
	return fmt.Sprint(x)
}

// WeightedPatterns reads preferred_filter_in/out: [[pattern, weight], ...].
func (v Version) WeightedPatterns(key string) []WeightedPattern {
	raw, _ := v[key].([]any)
	var out []WeightedPattern
	for _, item := range raw {
		pair, ok := item.([]any)
		if !ok || len(pair) < 2 {
			continue
		}
		p, _ := pair[0].(string)
		out = append(out, WeightedPattern{Pattern: p, Weight: Version{"w": pair[1]}.Float("w", 0)})
	}
	return out
}

type WeightedPattern struct {
	Pattern string
	Weight  float64
}

// normalizeSource reads a filter's source: "both", "nzb", "debrid", or one
// debrid account. Clyde writes an account as "debrid:<provider>" in any
// spelling ("debrid:realdebrid", "debrid:Real-Debrid"); the result is the
// account's debrid.Provider name ("realdebrid", "torbox").
func normalizeSource(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "both"
	}
	if rest, ok := strings.CutPrefix(strings.ToLower(s), "debrid:"); ok {
		return strings.NewReplacer("-", "", " ", "", "_", "").Replace(rest)
	}
	return s
}

// FilterPatterns reads filter_in/filter_out: plain strings (legacy) or
// {"pattern", "source"} objects.
func (v Version) FilterPatterns(key string) []FilterPattern {
	raw, _ := v[key].([]any)
	var out []FilterPattern
	for _, item := range raw {
		switch t := item.(type) {
		case map[string]any:
			p, _ := t["pattern"].(string)
			s, _ := t["source"].(string)
			out = append(out, FilterPattern{Pattern: p, Source: normalizeSource(s)})
		default:
			out = append(out, FilterPattern{Pattern: fmt.Sprint(t), Source: "both"})
		}
	}
	return out
}

type FilterPattern struct {
	Pattern string
	Source  string // both, nzb or debrid
}
