package webui

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/mdblist"
	"github.com/zab1996/clyde-instant/internal/tmdb"
)

// rowView is a configured row for the settings page.
type rowView struct {
	config.LibraryRow
	KindLabel, Detail string
	AtHome            bool // on Plex's Home
}

// Viewer is a person who may use the server, by plex.tv account id.
// Viewer is someone who may use the server; Friend: shared with on plex.tv
// (not the owner or Plex Home).
type Viewer struct {
	ID, Name string
	Friend   bool
}

type viewerTab struct {
	Viewer
	Own     bool   // has rows of their own
	Version string // their own Version, "" when they have everyone's
}

type rowsData struct {
	User             string // "" everyone
	UserName         string
	Tabs             []viewerTab
	MoviesOwn, TVOwn bool

	Movies, TV                  []rowView
	Kinds                       []config.RowKind
	MovieGenres, TVGenres       []tmdb.Named
	MovieProviders, TVProviders []tmdb.Named
	Languages, Countries        []tmdb.Named
	Region                      string
}

func nameOf(list []tmdb.Named, id int) string {
	for _, n := range list {
		if n.ID == id {
			return n.Name
		}
	}
	return "#" + strconv.Itoa(id)
}

func nameOfCode(list []tmdb.Named, code string) string {
	for _, n := range list {
		if n.Code == code {
			return n.Name
		}
	}
	return code
}

// rowsPageData gathers the rows and the genre, service, language and country names (from TMDB,
// cached a day; empty without a TMDB key).
func (s *Server) rowsPageData(ctx context.Context, user string) rowsData {
	c := s.Config.Get()
	d := rowsData{Kinds: config.RowKinds, Region: c.RowRegion()}
	for _, v := range s.rowViewers(ctx) {
		_, own := c.Rows.Users[v.ID]
		d.Tabs = append(d.Tabs, viewerTab{v, own, c.UserVersions[v.ID]})
		if v.ID == user {
			d.User, d.UserName = v.ID, v.Name
		}
	}
	if lib := s.App.Library(); lib != nil && lib.TMDB != nil {
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		d.MovieGenres, _ = lib.TMDB.Genres(ctx, false)
		d.TVGenres, _ = lib.TMDB.Genres(ctx, true)
		d.MovieProviders, _ = lib.TMDB.Providers(ctx, false, d.Region)
		d.TVProviders, _ = lib.TMDB.Providers(ctx, true, d.Region)
		d.Languages, _ = lib.TMDB.Languages(ctx)
		d.Countries, _ = lib.TMDB.Countries(ctx)
	}
	view := func(tv bool, rows []config.LibraryRow) []rowView {
		genres, providers := d.MovieGenres, d.MovieProviders
		if tv {
			genres, providers = d.TVGenres, d.TVProviders
		}
		var out []rowView
		for _, r := range rows {
			v := rowView{LibraryRow: r, AtHome: r.OnHome(map[bool]string{true: "tv", false: "movies"}[tv])}
			if k, ok := config.KindOf(r.Kind); ok {
				v.KindLabel = k.Label
			}
			var parts []string
			if r.Genre > 0 {
				parts = append(parts, nameOf(genres, r.Genre))
			}
			if r.Provider > 0 {
				parts = append(parts, nameOf(providers, r.Provider)+" ("+d.Region+")")
			}
			if r.Language != "" {
				parts = append(parts, nameOfCode(d.Languages, r.Language))
			}
			if r.Country != "" {
				parts = append(parts, "from "+nameOfCode(d.Countries, r.Country))
			}
			switch {
			case r.YearFrom > 0 && r.YearTo > 0:
				parts = append(parts, fmt.Sprintf("%d–%d", r.YearFrom, r.YearTo))
			case r.YearFrom > 0:
				parts = append(parts, fmt.Sprintf("from %d", r.YearFrom))
			case r.YearTo > 0:
				parts = append(parts, fmt.Sprintf("until %d", r.YearTo))
			}
			if r.Sort != "" && r.Sort != "popular" {
				parts = append(parts, map[string]string{"rating": "best rated", "newest": "newest first"}[r.Sort])
			}
			if r.MinVotes > 0 {
				parts = append(parts, fmt.Sprintf("≥ %d votes", r.MinVotes))
			}
			if r.List != "" {
				parts = append(parts, "list "+r.List)
			}
			if r.HomeTitle != "" && v.AtHome {
				parts = append(parts, "called “"+r.HomeTitle+"” on Home")
			}
			v.Detail = strings.Join(parts, " · ")
			out = append(out, v)
		}
		return out
	}
	var movies, tv []config.LibraryRow
	movies, d.MoviesOwn = c.RowsForUser("movies", d.User)
	tv, d.TVOwn = c.RowsForUser("tv", d.User)
	d.Movies, d.TV = view(false, movies), view(true, tv)
	return d
}

// rowViewers are the people rows can be set for: who plex.tv lists now, and
// anyone with saved rows (so those stay reachable if plex.tv cannot be asked
// or the person left).
func (s *Server) rowViewers(ctx context.Context) []Viewer {
	var out []Viewer
	if s.Viewers != nil {
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		vs, err := s.Viewers(ctx)
		if err != nil {
			slog.Warn("cannot list Plex Home members", "err", err)
		}
		out = append(out, vs...)
	}
	known := map[string]bool{}
	for _, v := range out {
		known[v.ID] = true
	}
	var saved []Viewer
	for id, u := range s.Config.Get().Rows.Users {
		if !known[id] {
			saved = append(saved, Viewer{ID: id, Name: u.Name})
		}
	}
	sort.Slice(saved, func(i, j int) bool { return saved[i].Name < saved[j].Name })
	return append(out, saved...)
}

// reorder puts rows in the order of ids; rows not named (added meanwhile in
// another tab) keep their place at the end.
func reorder(rows []config.LibraryRow, ids []string) []config.LibraryRow {
	out := make([]config.LibraryRow, 0, len(rows))
	used := map[string]bool{}
	for _, id := range ids {
		for _, r := range rows {
			if r.ID == id && !used[id] {
				used[id] = true
				out = append(out, r)
			}
		}
	}
	for _, r := range rows {
		if !used[r.ID] {
			out = append(out, r)
		}
	}
	return out
}

// saveRows changes one library's rows, for everyone or one viewer: toggle,
// order, rename, delete, add, reset; or the streaming region. A viewer's
// first change copies everyone's rows, which they then keep as their own.
func (s *Server) saveRows(r *http.Request) (string, error) {
	section := r.FormValue("library")
	if section != "tv" {
		section = "movies"
	}
	action, id := r.FormValue("action"), r.FormValue("id")
	msg := "Rows saved"
	user, name := r.FormValue("user"), ""
	if user != "" {
		for _, v := range s.rowViewers(r.Context()) {
			if v.ID == user {
				name = v.Name
			}
		}
		if name == "" {
			return "", fmt.Errorf("no such person")
		}
	}
	if action == "copy" {
		return s.copyRows(r, user, name)
	}
	err := s.Config.Update(func(c *config.Config) error {
		if action == "region" {
			c.Rows.Region = strings.ToUpper(strings.TrimSpace(r.FormValue("region")))
			msg = "Region saved"
			return nil
		}
		current, _ := c.RowsForUser(section, user)
		rows := append([]config.LibraryRow{}, current...)
		at := -1
		for i, x := range rows {
			if x.ID == id {
				at = i
			}
		}
		switch action {
		case "reset":
			rows = nil
			msg = "Rows reset to the defaults"
			if user != "" {
				msg = name + " sees everyone's rows again"
			}
		case "order":
			rows = reorder(rows, strings.Split(r.FormValue("order"), ","))
		case "add":
			row, err := rowFromForm(r, section)
			if err != nil {
				return err
			}
			row.ID = config.NewID()
			rows = append(rows, row)
			msg = "Row added: " + row.Title
		default:
			if at < 0 {
				return fmt.Errorf("no such row")
			}
			switch action {
			case "toggle":
				rows[at].Enabled = !rows[at].Enabled
			case "toggle_home":
				on := !rows[at].OnHome(section)
				rows[at].Home = &on
			case "rename":
				if t := strings.TrimSpace(r.FormValue("title")); t != "" {
					rows[at].Title, rows[at].HomeTitle = t, "" // one name again
				}
			case "delete":
				rows = append(rows[:at], rows[at+1:]...)
				msg = "Row removed"
			}
		}
		c.SetRows(section, user, name, rows)
		return nil
	})
	return msg, err
}

// copyRows gives the rows of both libraries that user (or everyone, "")
// sees to someone else: one person, everyone ("*"), or all people ("all").
// They become the target's own rows, as if set up by hand.
func (s *Server) copyRows(r *http.Request, user, name string) (string, error) {
	to := r.FormValue("to")
	viewers := s.rowViewers(r.Context())
	type target struct{ id, name string }
	var targets []target
	switch to {
	case "":
		return "", fmt.Errorf("choose who to copy the rows to")
	case "*":
		if user == "" {
			return "", fmt.Errorf("these are everyone's rows already")
		}
		targets = []target{{"", "everyone"}}
	case "all":
		for _, v := range viewers {
			if v.ID != user {
				targets = append(targets, target{v.ID, v.Name})
			}
		}
	default:
		for _, v := range viewers {
			if v.ID == to && to != user {
				targets = []target{{v.ID, v.Name}}
			}
		}
		if len(targets) == 0 {
			return "", fmt.Errorf("no such person")
		}
	}
	if len(targets) == 0 {
		return "", fmt.Errorf("nobody else to copy the rows to")
	}
	err := s.Config.Update(func(c *config.Config) error {
		for _, section := range []string{"movies", "tv"} {
			rows, _ := c.RowsForUser(section, user)
			for _, t := range targets {
				c.SetRows(section, t.id, t.name, append([]config.LibraryRow{}, rows...))
			}
		}
		return nil
	})
	from := "Everyone's rows"
	if user != "" {
		from = name + "'s rows"
	}
	if len(targets) == 1 {
		return from + " copied to " + targets[0].name, err
	}
	return fmt.Sprintf("%s copied to %d people", from, len(targets)), err
}

var (
	rowLanguage = regexp.MustCompile(`^[a-z]{2}$`)
	rowCountry  = regexp.MustCompile(`^[A-Z]{2}$`)
)

func rowFromForm(r *http.Request, section string) (config.LibraryRow, error) {
	kind := r.FormValue("kind")
	k, ok := config.KindOf(kind)
	if !ok || (section == "tv" && !k.TV) || (section == "movies" && !k.Movies) {
		return config.LibraryRow{}, fmt.Errorf("that row is not available here")
	}
	num := func(name string) int { n, _ := strconv.Atoi(strings.TrimSpace(r.FormValue(name))); return n }
	row := config.LibraryRow{Kind: kind, Enabled: true, Title: strings.TrimSpace(r.FormValue("title"))}
	switch kind {
	case "genre":
		row.Genre = num("genre")
		if row.Genre == 0 {
			return row, fmt.Errorf("pick a genre")
		}
	case "provider":
		row.Provider = num("provider")
		if row.Provider == 0 {
			return row, fmt.Errorf("pick a streaming service")
		}
	case "decade":
		row.YearFrom, row.YearTo = num("year_from"), num("year_to")
		if row.YearFrom == 0 && row.YearTo == 0 {
			return row, fmt.Errorf("give a year range")
		}
	case "discover":
		row.Genre, row.Provider, row.YearFrom, row.YearTo, row.MinVotes = num("genre"), num("provider"), num("year_from"), num("year_to"), num("min_votes")
		row.Sort, row.Language, row.Country = r.FormValue("sort"), r.FormValue("language"), r.FormValue("country")
		if row.Language != "" && !rowLanguage.MatchString(row.Language) {
			return row, fmt.Errorf("pick a language from the list")
		}
		if row.Country != "" && !rowCountry.MatchString(row.Country) {
			return row, fmt.Errorf("pick a country from the list")
		}
	case "tmdb_list":
		row.List = strings.TrimSpace(r.FormValue("list"))
		if i := strings.Index(row.List, "/list/"); i >= 0 { // a pasted list URL
			row.List = row.List[i+len("/list/"):]
		}
		row.List = strings.SplitN(strings.SplitN(row.List, "-", 2)[0], "?", 2)[0]
		if _, err := strconv.Atoi(row.List); err != nil {
			return row, fmt.Errorf("give the TMDB list's number (from its address)")
		}
	case "mdblist":
		row.List = mdblist.Path(r.FormValue("mdblist"))
		if row.List == "" {
			return row, fmt.Errorf("give the MDBList list's address (mdblist.com/lists/someone/list-name)")
		}
	}
	if row.Sort == "" && (kind == "genre" || kind == "provider" || kind == "decade") {
		row.Sort = r.FormValue("sort")
	}
	if row.Title == "" {
		row.Title = k.Label
	}
	return row, nil
}
