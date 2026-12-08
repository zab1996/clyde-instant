package webui

import (
	"net/http"
	"strings"

	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/lang"
)

// keepSubSecrets keeps saved keys and passwords a form left empty, and
// drops the ones whose Remove box is ticked.
func keepSubSecrets(o, old config.Subtitles, r *http.Request) config.Subtitles {
	keep := func(v *string, saved, clear string) {
		if r.FormValue(clear) == "on" {
			*v = ""
		} else if *v == "" {
			*v = saved
		}
	}
	keep(&o.APIKey, old.APIKey, "clear")
	if o.Password == "" && o.Username == old.Username {
		o.Password = old.Password
	}
	if o.OrgPassword == "" && o.OrgUsername == old.OrgUsername {
		o.OrgPassword = old.OrgPassword
	}
	if o.OrgUsername == "" {
		o.OrgPassword = ""
	}
	keep(&o.SubDLKey, old.SubDLKey, "clear_subdl")
	keep(&o.SubSourceKey, old.SubSourceKey, "clear_subsource")
	return o
}

func subsFromForm(r *http.Request) config.Subtitles {
	var langs []string
	seen := map[string]bool{}
	for _, l := range strings.FieldsFunc(r.FormValue("languages"), func(r rune) bool { return r == ',' || r == ' ' }) {
		if x, ok := lang.Find(l); ok && !seen[x.Code1] {
			seen[x.Code1] = true
			langs = append(langs, x.Code1)
		}
	}
	hi := r.FormValue("hearing_impaired")
	if hi != "prefer" && hi != "avoid" {
		hi = ""
	}
	return config.Subtitles{APIKey: strings.TrimSpace(r.FormValue("api_key")), OpenSubtitles: r.FormValue("opensubtitles") == "on",
		OrgUsername: strings.TrimSpace(r.FormValue("org_username")), OrgPassword: r.FormValue("org_password"),
		Username: strings.TrimSpace(r.FormValue("username")), Password: r.FormValue("password"), Languages: langs,
		Auto: r.FormValue("auto") == "on", AddWhenEmbedded: r.FormValue("add_when_embedded") == "on", HearingImpaired: hi,
		SubDLKey: strings.TrimSpace(r.FormValue("subdl_key")), SubSourceKey: strings.TrimSpace(r.FormValue("subsource_key")),
		Gestdown: r.FormValue("gestdown") == "on", TVsubtitles: r.FormValue("tvsubtitles") == "on", Select: selectMode(r)}
}

// selectMode reads the "Turn subtitles on" choice: always, only for audio in
// another language (""), or never (only listed). Forms from before it was one
// choice sent two switches; those are still read.
func selectMode(r *http.Request) string {
	switch r.FormValue("subs_on") {
	case "always":
		return "always"
	case "foreign":
		return ""
	case "never":
		return "never"
	}
	switch {
	case r.FormValue("always_on") == "on":
		return "always"
	case r.FormValue("foreign_on") == "on":
		return ""
	}
	return "never"
}
