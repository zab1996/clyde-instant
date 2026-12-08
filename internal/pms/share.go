package pms

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/zab1996/clyde-instant/internal/catalog"
)

// Limits on a friend's share, as the owner sets them in Plex (Restrictions):
// plex.tv writes them as "contentRating=G,PG", "contentRating!=R",
// "contentRating<=PG-13", clauses joined by "|". Clyde Instant has no labels,
// so label clauses are ignored. A title with no known rating is kept out by
// an allow list or a ceiling, and let through by a deny list.

type shareClause struct {
	op     string // "=", "!=", "<=", ">="
	values []string
}

type shareRule []shareClause

func parseShareRule(spec string) shareRule {
	var out shareRule
	for _, raw := range strings.Split(spec, "|") {
		raw = strings.TrimSpace(raw)
		if !strings.HasPrefix(raw, "contentRating") {
			continue
		}
		rest := strings.TrimPrefix(raw, "contentRating")
		var c shareClause
		for _, op := range [][2]string{{"!=", "!="}, {"<<=", "<="}, {">>=", ">="}, {"<=", "<="}, {">=", ">="}, {"=", "="}} {
			if strings.HasPrefix(rest, op[0]) {
				c.op, rest = op[1], strings.TrimPrefix(rest, op[0])
				break
			}
		}
		if c.op == "" {
			continue
		}
		if v, err := url.QueryUnescape(rest); err == nil {
			rest = v
		}
		for _, v := range strings.Split(rest, ",") {
			if v = strings.TrimSpace(v); v != "" {
				c.values = append(c.values, v)
			}
		}
		if len(c.values) > 0 {
			out = append(out, c)
		}
	}
	return out
}

// ratingAge places US film and TV ratings on one age scale, so "PG" and
// "TV-PG" compare alike. -1: unknown.
func ratingAge(r string) int {
	if i := strings.IndexByte(r, '/'); i >= 0 {
		r = r[i+1:] // "us/PG-13"
	}
	switch strings.ToUpper(strings.TrimSpace(r)) {
	case "G", "TV-Y", "TV-G":
		return 0
	case "TV-Y7", "TV-Y7-FV":
		return 7
	case "PG", "TV-PG":
		return 10
	case "PG-13":
		return 13
	case "TV-14":
		return 14
	case "R", "TV-MA":
		return 17
	case "NC-17":
		return 18
	}
	return -1
}

func sameRating(a, b string) bool {
	if i := strings.IndexByte(b, '/'); i >= 0 {
		b = b[i+1:]
	}
	if strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) {
		return true
	}
	x, y := ratingAge(a), ratingAge(b)
	return x >= 0 && x == y
}

// allows reports whether a title with this rating may be seen.
func (rule shareRule) allows(rating string) bool {
	age := ratingAge(rating)
	for _, c := range rule {
		switch c.op {
		case "=":
			ok := false
			for _, v := range c.values {
				ok = ok || (rating != "" && sameRating(rating, v))
			}
			if !ok {
				return false
			}
		case "!=":
			for _, v := range c.values {
				if rating != "" && sameRating(rating, v) {
					return false
				}
			}
		case "<=", ">=":
			limit := ratingAge(c.values[0])
			if age < 0 || limit < 0 {
				return false
			}
			if (c.op == "<=" && age > limit) || (c.op == ">=" && age < limit) {
				return false
			}
		}
	}
	return true
}

// shareLimits are a viewer's limits for movies and for TV.
type shareLimits struct{ movies, tv shareRule }

type shareKey struct{}

func withShareLimits(ctx context.Context, movies, tv string) context.Context {
	l := shareLimits{parseShareRule(movies), parseShareRule(tv)}
	if len(l.movies) == 0 && len(l.tv) == 0 {
		return ctx
	}
	return context.WithValue(ctx, shareKey{}, l)
}

func limitsOf(ctx context.Context) (shareLimits, bool) {
	l, ok := ctx.Value(shareKey{}).(shareLimits)
	return l, ok
}

// mayWatch reports whether the viewer may see a film or episode.
func mayWatch(ctx context.Context, m *catalog.Movie) bool {
	l, ok := limitsOf(ctx)
	if !ok || m == nil {
		return true
	}
	if m.IsEpisode() && m.Show != nil {
		return l.tv.allows(m.Show.ContentRating)
	}
	return l.movies.allows(m.ContentRating)
}

// pruneShared drops the films, shows and episodes a viewer's share does not
// allow from an answer, wherever they are in it (lists, hubs, search).
func pruneShared(ctx context.Context, n *Node) {
	l, ok := limitsOf(ctx)
	if !ok {
		return
	}
	prune(n, l)
}

func prune(n *Node, l shareLimits) {
	kept := n.Children[:0]
	for _, ch := range n.Children {
		if ch.Tag == "Video" || ch.Tag == "Directory" {
			rating, _ := attr(ch, "contentRating").(string)
			switch xmlValue(attr(ch, "type")) {
			case "movie":
				if !l.movies.allows(rating) {
					continue
				}
			case "show", "episode":
				if !l.tv.allows(rating) {
					continue
				}
			}
		}
		prune(ch, l)
		kept = append(kept, ch)
	}
	n.Children = kept
}

// contentRatings answers Plex's sharing screen, which offers the ratings a
// library holds when the owner limits a friend's share. The whole catalogue
// is there, so it is every US rating of the library's kind.
func (s *Server) contentRatings(w http.ResponseWriter, r *http.Request) {
	ratings := []string{"G", "PG", "PG-13", "R", "NC-17"}
	if id, _ := strconv.Atoi(r.PathValue("id")); id == tvSectionID {
		ratings = []string{"TV-Y", "TV-Y7", "TV-G", "TV-PG", "TV-14", "TV-MA"}
	}
	c := Container(A("size", len(ratings)), A("allowSync", 0), A("title1", "Content Rating"))
	for _, rt := range ratings {
		c.Add(N("Directory", "Directory", A("key", url.PathEscape(rt)), A("title", rt), A("type", "contentRating")))
	}
	writeNode(w, r, c)
}
