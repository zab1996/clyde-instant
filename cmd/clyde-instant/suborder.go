package main

import (
	"context"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/catalog"
	"github.com/zab1996/clyde-instant/internal/tmdb"
	"github.com/zab1996/clyde-instant/internal/tvdb"
)

// episodeOrders maps TMDB's episode numbers to TheTVDB's, which subtitle
// sites use. They differ mostly for anime split into cours: TMDB has Solo
// Leveling as one season of 25, TheTVDB (and the sites) as 12 + 13.
// With a TheTVDB key it reads TheTVDB's order; without one, TMDB's own
// "TV" episode group, which mirrors it for most anime.
type episodeOrders struct {
	tmdb *tmdb.Client
	tvdb *tvdb.Client

	mu    sync.Mutex
	shows map[int]orderMap // by TMDB show id
}

type orderMap struct {
	alt map[[2]int][2]int // TMDB season/episode -> TheTVDB's; only differing ones
	at  time.Time
}

const (
	orderTTL       = 24 * time.Hour
	orderFailedTTL = 30 * time.Minute
)

func newEpisodeOrders(t *tmdb.Client, v *tvdb.Client) *episodeOrders {
	return &episodeOrders{tmdb: t, tvdb: v, shows: map[int]orderMap{}}
}

// Alt is episode m's season and number in TheTVDB's order; ok is false when
// it is the same as TMDB's or cannot be told.
func (o *episodeOrders) Alt(ctx context.Context, m *catalog.Movie) (season, episode int, ok bool) {
	if o == nil || m == nil || !m.IsEpisode() || m.Show == nil {
		return 0, 0, false
	}
	id := m.Show.TMDBID
	o.mu.Lock()
	om, have := o.shows[id]
	o.mu.Unlock()
	if !have || time.Since(om.at) > orderTTL {
		alt, err := o.build(ctx, m.Show)
		om = orderMap{alt: alt, at: time.Now()}
		if err != nil {
			slog.Debug("episode order lookup failed", "show", m.Show.Title, "err", err)
			om.at = om.at.Add(orderFailedTTL - orderTTL)
		}
		o.mu.Lock()
		if len(o.shows) > 2000 {
			clear(o.shows)
		}
		o.shows[id] = om
		o.mu.Unlock()
	}
	a, ok := om.alt[[2]int{m.Season, m.Number}]
	return a[0], a[1], ok
}

func (o *episodeOrders) build(ctx context.Context, sh *catalog.Show) (map[[2]int][2]int, error) {
	if o.tvdb != nil && sh.TVDBID > 0 {
		eps, err := o.tvdb.Episodes(ctx, sh.TVDBID)
		if err == nil && len(eps) > 0 {
			return byPosition(tmdbOrder(sh), eps), nil
		}
		if err != nil {
			slog.Debug("thetvdb episodes failed, trying TMDB's TV order", "show", sh.Title, "err", err)
		}
	}
	if o.tmdb == nil {
		return nil, nil
	}
	return o.fromGroup(ctx, sh.TMDBID)
}

// tmdbOrder lists a show's regular episodes as TMDB numbers them.
func tmdbOrder(sh *catalog.Show) [][2]int {
	seasons := append([]*catalog.Season(nil), sh.Seasons...)
	sort.Slice(seasons, func(i, j int) bool { return seasons[i].Number < seasons[j].Number })
	var out [][2]int
	for _, se := range seasons {
		if se.Number <= 0 {
			continue
		}
		for e := 1; e <= se.Episodes; e++ {
			out = append(out, [2]int{se.Number, e})
		}
	}
	return out
}

// byPosition pairs TMDB's regular episodes with TheTVDB's in broadcast
// order: the n-th of one is the n-th of the other. Specials are left out
// on both sides. Only when the two have the same number of seasons'
// worth of episodes so far is it trusted: else nothing is mapped.
func byPosition(tm [][2]int, eps []tvdb.Episode) map[[2]int][2]int {
	var tv [][2]int
	for _, e := range eps {
		if e.Season > 0 && e.Number > 0 {
			tv = append(tv, [2]int{e.Season, e.Number})
		}
	}
	sort.Slice(tv, func(i, j int) bool {
		if tv[i][0] != tv[j][0] {
			return tv[i][0] < tv[j][0]
		}
		return tv[i][1] < tv[j][1]
	})
	// TMDB may list episodes TheTVDB does not have yet, or the reverse:
	// a difference of more than a few means the orders hold different
	// episodes, and pairing by position would be wrong.
	if d := len(tm) - len(tv); d > 3 || d < -3 {
		return nil
	}
	out := map[[2]int][2]int{}
	for i := 0; i < len(tm) && i < len(tv); i++ {
		if tm[i] != tv[i] {
			out[tm[i]] = tv[i]
		}
	}
	return out
}

var seasonNumber = regexp.MustCompile(`(?i)\bseason\s*(\d+)`)

// fromGroup reads TMDB's "TV" episode group (type 6): seasons as broadcast.
func (o *episodeOrders) fromGroup(ctx context.Context, showID int) (map[[2]int][2]int, error) {
	refs, err := o.tmdb.EpisodeGroups(ctx, showID)
	if err != nil {
		return nil, err
	}
	var ref *tmdb.EpisodeGroupRef
	for i := range refs {
		if refs[i].Type == 6 {
			ref = &refs[i]
			break
		}
	}
	if ref == nil {
		return nil, nil
	}
	g, err := o.tmdb.EpisodeGroupByID(ctx, ref.ID)
	if err != nil {
		return nil, err
	}
	groups := g.Groups
	sort.Slice(groups, func(i, j int) bool { return groups[i].Order < groups[j].Order })
	out := map[[2]int][2]int{}
	next := 1
	for _, gr := range groups {
		if strings.Contains(strings.ToLower(gr.Name), "special") {
			continue
		}
		season := next
		if m := seasonNumber.FindStringSubmatch(gr.Name); m != nil {
			season, _ = strconv.Atoi(m[1])
		}
		next = season + 1
		eps := gr.Episodes
		sort.Slice(eps, func(i, j int) bool { return eps[i].Order < eps[j].Order })
		for i, e := range eps {
			from, to := [2]int{e.SeasonNumber, e.EpisodeNumber}, [2]int{season, i + 1}
			if e.SeasonNumber > 0 && from != to {
				out[from] = to
			}
		}
	}
	return out, nil
}
