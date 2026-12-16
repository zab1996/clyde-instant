package webui

import (
	"html"
	"html/template"
	"net/http"
	"regexp"
	"strings"
)

// releasesPage lists Clyde Instant's releases on GitHub with their notes.
func (s *Server) releasesPage(w http.ResponseWriter, r *http.Request) {
	data := map[string]any{"GitHub": releasesPageURL}
	if !s.checksOn() {
		data["Off"] = true
		s.render(w, r, "releases", data)
		return
	}
	list, err := s.releaseNotes(r.Context())
	if err != nil {
		data["Err"] = err.Error()
	}
	type entry struct {
		Release
		Current, Newer bool
	}
	var out []entry
	seen := false
	for _, rel := range list {
		cur := sameVersion(AppVersion, rel.Tag)
		out = append(out, entry{Release: rel, Current: cur, Newer: !seen && !cur && strings.Contains(AppVersion, ".")})
		seen = seen || cur
	}
	if !seen { // a local build or one older than the list: by number
		for i := range out {
			out[i].Newer = versionLess(AppVersion, out[i].Tag)
		}
	}
	data["Releases"] = out
	s.render(w, r, "releases", data)
}

// Release notes are written in a small part of Markdown: headings, bullet
// and numbered lists, paragraphs, **bold**, `code` and [links](https://…).
// Everything else shows as text; the text is escaped before any of it is
// turned into tags.
var (
	mdBold = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	mdCode = regexp.MustCompile("`([^`]+)`")
	mdLink = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^\s)]+)\)`)
	mdNum  = regexp.MustCompile(`^\d+[.)] `)
)

func mdInline(s string) string {
	s = html.EscapeString(s)
	var codes []string // kept out of the other rules
	s = mdCode.ReplaceAllStringFunc(s, func(m string) string {
		codes = append(codes, "<code>"+m[1:len(m)-1]+"</code>")
		return "\x00"
	})
	s = mdLink.ReplaceAllString(s, `<a href="$2" target="_blank" rel="noopener">$1</a>`)
	s = mdBold.ReplaceAllString(s, "<strong>$1</strong>")
	for _, c := range codes {
		s = strings.Replace(s, "\x00", c, 1)
	}
	return s
}

// markdown renders release notes as HTML.
func markdown(src string) template.HTML {
	var b strings.Builder
	list := ""        // "ul" or "ol" while one is open
	var item []string // the open list item's lines
	var para []string
	endItem := func() {
		if len(item) > 0 {
			b.WriteString("<li>" + mdInline(strings.Join(item, " ")) + "</li>\n")
			item = nil
		}
	}
	endBlock := func() {
		if len(para) > 0 {
			b.WriteString("<p>" + mdInline(strings.Join(para, " ")) + "</p>\n")
			para = nil
		}
		endItem()
		if list != "" {
			b.WriteString("</" + list + ">\n")
			list = ""
		}
	}
	startItem := func(kind, text string) {
		if list != kind {
			endBlock()
			b.WriteString("<" + kind + ">\n")
			list = kind
		}
		endItem()
		item = []string{text}
	}
	for _, line := range strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(line)
		switch {
		case t == "":
			endBlock()
		case strings.HasPrefix(t, "#"):
			endBlock()
			level := len(t) - len(strings.TrimLeft(t, "#"))
			tag := "h4"
			if level <= 2 {
				tag = "h3"
			}
			b.WriteString("<" + tag + ">" + mdInline(strings.TrimSpace(t[level:])) + "</" + tag + ">\n")
		case strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* "):
			startItem("ul", t[2:])
		case mdNum.MatchString(t):
			startItem("ol", mdNum.ReplaceAllString(t, ""))
		case len(item) > 0:
			item = append(item, t) // a wrapped line of the item above
		default:
			para = append(para, t)
		}
	}
	endBlock()
	return template.HTML(b.String()) // built from escaped text only
}
