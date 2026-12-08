package webui

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/tmdb"
)

// rowView is a configured row for the settings page.
type rowView struct {
	config.LibraryRow
	KindLabel, Detail string
}

type rowsData struct {
	Movies, TV                  []rowView
	Kinds                       []config.RowKind
	MovieGenres, TVGenres       []tmdb.Named
	MovieProviders, TVProviders []tmdb.Named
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

// rowsPageData gathers the rows and the genre and service names (from TMDB,
// cached a day; empty without a TMDB key).
func (s *Server) rowsPageData(ctx context.Context) rowsData {
	c := s.Config.Get()
	d := rowsData{Kinds: config.RowKinds, Region: c.RowRegion()}
	if lib := s.App.Library(); lib != nil && lib.TMDB != nil {
		ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		d.MovieGenres, _ = lib.TMDB.Genres(ctx, false)
		d.TVGenres, _ = lib.TMDB.Genres(ctx, true)
		d.MovieProviders, _ = lib.TMDB.Providers(ctx, false, d.Region)
		d.TVProviders, _ = lib.TMDB.Providers(ctx, true, d.Region)
	}
	view := func(tv bool, rows []config.LibraryRow) []rowView {
		genres, providers := d.MovieGenres, d.MovieProviders
		if tv {
			genres, providers = d.TVGenres, d.TVProviders
		}
		var out []rowView
		for _, r := range rows {
			v := rowView{LibraryRow: r}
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
			v.Detail = strings.Join(parts, " · ")
			out = append(out, v)
		}
		return out
	}
	d.Movies = view(false, c.RowsFor("movies"))
	d.TV = view(true, c.RowsFor("tv"))
	return d
}

// saveRows changes one library's rows: toggle, up, down, rename, delete,
// add, reset; or the streaming region.
func (s *Server) saveRows(r *http.Request) (string, error) {
	section := r.FormValue("library")
	if section != "tv" {
		section = "movies"
	}
	action, id := r.FormValue("action"), r.FormValue("id")
	msg := "Rows saved"
	err := s.Config.Update(func(c *config.Config) error {
		if action == "region" {
			c.Rows.Region = strings.ToUpper(strings.TrimSpace(r.FormValue("region")))
			msg = "Region saved"
			return nil
		}
		rows := append([]config.LibraryRow{}, c.RowsFor(section)...)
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
			case "up":
				if at > 0 {
					rows[at-1], rows[at] = rows[at], rows[at-1]
				}
			case "down":
				if at < len(rows)-1 {
					rows[at+1], rows[at] = rows[at], rows[at+1]
				}
			case "rename":
				if t := strings.TrimSpace(r.FormValue("title")); t != "" {
					rows[at].Title = t
				}
			case "delete":
				rows = append(rows[:at], rows[at+1:]...)
				msg = "Row removed"
			}
		}
		if section == "tv" {
			c.Rows.TV = rows
		} else {
			c.Rows.Movies = rows
		}
		return nil
	})
	return msg, err
}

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
		row.Sort = r.FormValue("sort")
	case "tmdb_list":
		row.List = strings.TrimSpace(r.FormValue("list"))
		if i := strings.Index(row.List, "/list/"); i >= 0 { // a pasted list URL
			row.List = row.List[i+len("/list/"):]
		}
		row.List = strings.SplitN(strings.SplitN(row.List, "-", 2)[0], "?", 2)[0]
		if _, err := strconv.Atoi(row.List); err != nil {
			return row, fmt.Errorf("give the TMDB list's number (from its address)")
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
