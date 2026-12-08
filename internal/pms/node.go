// Package pms implements the subset of the Plex Media Server HTTP protocol
// that the official Plex apps need to browse and play Clyde Instant's catalogue.
// Response shapes are checked against recordings of a real PMS in
// testdata/pms/sessions.
package pms

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Attr is one attribute. Values keep their Go type so JSON gets real numbers
// and booleans while XML gets PMS's string forms (booleans as "1"/"0").
type Attr struct {
	Key   string
	Value any
}

// Node is one element of a PMS response. The same tree renders as XML or as
// JSON; Tag is the XML element name and Key is the JSON array it joins
// (a movie is <Video> in XML but lives under "Metadata" in JSON).
type Node struct {
	Tag      string
	Key      string
	Attrs    []Attr
	Children []*Node
	// Single renders the node as one JSON object, not an array element
	// (PMS's Children and OnDeck wrappers).
	Single bool
}

func N(tag, key string, attrs ...Attr) *Node {
	return &Node{Tag: tag, Key: key, Attrs: attrs}
}

func A(key string, value any) Attr { return Attr{Key: key, Value: value} }

func (n *Node) Add(children ...*Node) *Node {
	for _, c := range children {
		if c != nil {
			n.Children = append(n.Children, c)
		}
	}
	return n
}

func (n *Node) Set(key string, value any) *Node {
	for i := range n.Attrs {
		if n.Attrs[i].Key == key {
			n.Attrs[i].Value = value
			return n
		}
	}
	n.Attrs = append(n.Attrs, Attr{key, value})
	return n
}

// Unset drops an attribute.
func (n *Node) Unset(key string) {
	n.Attrs = slices.DeleteFunc(n.Attrs, func(a Attr) bool { return a.Key == key })
}

// Container returns a <MediaContainer> whose size attribute is filled in at
// render time from the number of children.
func Container(attrs ...Attr) *Node {
	return &Node{Tag: "MediaContainer", Key: "MediaContainer", Attrs: attrs}
}

func xmlValue(v any) string {
	switch t := v.(type) {
	case bool:
		if t {
			return "1"
		}
		return "0"
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(t), 'f', -1, 32)
	default:
		return fmt.Sprint(t)
	}
}

func (n *Node) writeXML(b *strings.Builder) {
	b.WriteString("<")
	b.WriteString(n.Tag)
	for _, a := range n.Attrs {
		b.WriteString(" ")
		b.WriteString(a.Key)
		b.WriteString(`="`)
		b.WriteString(html.EscapeString(xmlValue(a.Value)))
		b.WriteString(`"`)
	}
	if len(n.Children) == 0 {
		b.WriteString(" />\n")
		return
	}
	b.WriteString(">\n")
	for _, c := range n.Children {
		c.writeXML(b)
	}
	b.WriteString("</")
	b.WriteString(n.Tag)
	b.WriteString(">\n")
}

func (n *Node) jsonValue() map[string]any {
	m := make(map[string]any, len(n.Attrs)+2)
	for _, a := range n.Attrs {
		m[a.Key] = a.Value
	}
	for _, c := range n.Children {
		if c.Single {
			m[c.Key] = c.jsonValue()
			continue
		}
		arr, _ := m[c.Key].([]any)
		m[c.Key] = append(arr, c.jsonValue())
	}
	return m
}

// withSize sets size on a MediaContainer unless the handler set it already.
func (n *Node) withSize() *Node {
	for _, a := range n.Attrs {
		if a.Key == "size" {
			return n
		}
	}
	n.Attrs = append([]Attr{{"size", len(n.Children)}}, n.Attrs...)
	return n
}

// XML renders the PMS XML form, including the XML declaration.
func (n *Node) XML() string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	n.writeXML(&b)
	return b.String()
}

func (n *Node) JSON() ([]byte, error) {
	return json.Marshal(map[string]any{n.Key: n.jsonValue()})
}

// wantsJSON follows PMS: JSON only when the client asks for it.
func wantsJSON(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "application/json")
}

func writeNode(w http.ResponseWriter, r *http.Request, n *Node) {
	pruneShared(r.Context(), n)
	if n.Tag == "MediaContainer" {
		n.withSize()
	}
	w.Header().Set("X-Plex-Protocol", "1.0")
	w.Header().Set("Cache-Control", "no-cache")
	if wantsJSON(r) {
		body, err := n.JSON()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
		return
	}
	w.Header().Set("Content-Type", "text/xml;charset=utf-8")
	_, _ = w.Write([]byte(n.XML()))
}

// page applies X-Plex-Container-Start/Size (header or query) to a list and
// returns the window plus the attributes PMS puts on paged containers.
// Clients read totalSize to tell an empty library from an unpaged answer.
func page[T any](r *http.Request, items []T) ([]T, []Attr) {
	get := func(k string) (int, bool) {
		v := r.Header.Get(k)
		if v == "" {
			v = r.URL.Query().Get(k)
		}
		if v == "" {
			return 0, false
		}
		n, err := strconv.Atoi(v)
		return n, err == nil && n >= 0
	}
	total := len(items)
	start, _ := get("X-Plex-Container-Start")
	start = min(start, total)
	end := total
	if size, ok := get("X-Plex-Container-Size"); ok {
		end = min(start+size, total)
	}
	return items[start:end], []Attr{A("totalSize", total), A("offset", start)}
}
