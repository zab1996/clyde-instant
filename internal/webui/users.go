package webui

import (
	"errors"
	"net/http"
	"net/url"
	"slices"

	"github.com/zab1996/clyde-instant/internal/config"
)

// The Users page: what each person gets. Everyone has the active Version and
// the same library rows; a person can have their own of either.

type usersData struct {
	Rows     rowsData
	Versions []string
	Active   string // everyone's Version
	Own      string // this person's, "" when they have everyone's
	Away     string // the away-from-home Version of this person (or everyone's), "" as at home
}

func (s *Server) usersPage(w http.ResponseWriter, r *http.Request) {
	versions, active := s.App.Versions()
	c := s.Config.Get()
	d := usersData{Rows: s.rowsPageData(r.Context(), r.URL.Query().Get("user")), Active: active}
	for name := range versions {
		d.Versions = append(d.Versions, name)
	}
	slices.Sort(d.Versions)
	if v := c.UserVersions[d.Rows.User]; versions[v] != nil {
		d.Own = v
	}
	if v := c.AwayVersions[awayKey(d.Rows.User)]; versions[v] != nil {
		d.Away = v
	}
	s.render(w, r, "users", map[string]any{"U": d, "Rows": d.Rows, "Return": usersURL(d.Rows.User), "C": c})
}

func usersURL(user string) string {
	if user == "" {
		return prefix + "/users"
	}
	return prefix + "/users?user=" + url.QueryEscape(user)
}

// usersVersion sets the Version of everyone (user "") or one person; version
// "" gives a person everyone's again.
func (s *Server) usersVersion(w http.ResponseWriter, r *http.Request) {
	user, version := r.FormValue("user"), r.FormValue("version")
	msg, err := s.saveUserVersion(r, user, version)
	if err == nil && r.Form.Has("away") {
		var away string
		away, err = s.saveAwayVersion(r, user, r.FormValue("away"))
		msg += ". " + away
	}
	if err != nil {
		msg = "Not saved: " + err.Error()
	}
	back(w, r, usersURL(user), msg)
}

// awayKey is where AwayVersions keeps a person's away Version ("*" everyone).
func awayKey(user string) string {
	if user == "" {
		return "*"
	}
	return user
}

// saveAwayVersion sets the Version used away from home for everyone (user "")
// or one person; "" means the same as at home.
func (s *Server) saveAwayVersion(r *http.Request, user, version string) (string, error) {
	if versions, _ := s.App.Versions(); version != "" && versions[version] == nil {
		return "", errors.New("no such Version")
	}
	err := s.Config.Update(func(c *config.Config) error {
		if version == "" {
			delete(c.AwayVersions, awayKey(user))
			return nil
		}
		if c.AwayVersions == nil {
			c.AwayVersions = map[string]string{}
		}
		c.AwayVersions[awayKey(user)] = version
		return nil
	})
	if version == "" {
		return "Away from home: same as at home", err
	}
	return "Away from home: " + version, err
}

func (s *Server) saveUserVersion(r *http.Request, user, version string) (string, error) {
	if user == "" {
		return "Everyone now has " + version, s.App.SetActiveVersion(version)
	}
	who := s.rowViewers(r.Context())
	at := slices.IndexFunc(who, func(v Viewer) bool { return v.ID == user })
	if at < 0 {
		return "", errors.New("no such person")
	}
	if versions, _ := s.App.Versions(); version != "" && versions[version] == nil {
		return "", errors.New("no such Version")
	}
	err := s.Config.Update(func(c *config.Config) error {
		if version == "" {
			delete(c.UserVersions, user)
			return nil
		}
		if c.UserVersions == nil {
			c.UserVersions = map[string]string{}
		}
		c.UserVersions[user] = version
		return nil
	})
	if version == "" {
		return who[at].Name + " has everyone's Version", err
	}
	return who[at].Name + " now has " + version, err
}
