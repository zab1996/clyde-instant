package webui

import (
	"html/template"
	"net/http"
	"strings"

	"github.com/zab1996/clyde-instant/internal/config"
)

// The setup wizard.

// setupSteps are the wizard's pages, after Plex sign-in (which claims the
// server) has already happened.
var setupSteps = []struct{ Key, Num, Title string }{
	{"plex", "1", "Your Plex server"},
	{"sources", "2", "Connect your services"},
	{"metadata", "3", "Metadata"},
	{"versions", "3a", "Versions"},
	{"subtitles", "4", "Subtitles"},
	{"review", "5", "Review & start"},
}

func (s *Server) setupPage(w http.ResponseWriter, r *http.Request) {
	step := r.URL.Query().Get("step")
	idx := 0
	for i, st := range setupSteps {
		if st.Key == step {
			idx = i
		}
	}
	data := s.settingsData(r, prefix+"/setup?step="+setupSteps[idx].Key)
	data["Q"] = template.URL("step=" + setupSteps[idx].Key + "&") // a fixed key; plain text would be escaped
	data["Steps"] = setupSteps
	data["Cur"] = setupSteps[idx]
	data["Step"] = idx
	data["StepKey"] = setupSteps[idx].Key
	if idx > 0 {
		data["Prev"] = setupSteps[idx-1].Key
	}
	if idx < len(setupSteps)-1 {
		data["Next"] = setupSteps[idx+1].Key
	}
	st := s.App.Status(r.Context())
	data["S"] = st
	data["IndexerUse"] = indexerUse(st)
	switch setupSteps[idx].Key {
	case "sources":
		data["Keys"] = s.keyRows("realdebrid", "torbox")
		c := s.Config.Get()
		data["UseUsenet"] = len(c.Usenet) > 0 || len(c.Indexers) > 0 || r.URL.Query().Get("usenet") != "" || r.URL.Query().Get("indexer") != ""
	case "metadata":
		data["Keys"] = s.keyRows("tmdb", "tvdb")
	case "versions":
		data["Rows"] = s.versionRows(r.Context())
		data["Return"] = prefix + "/setup?step=versions"
	case "review":
		data["Checks"] = s.setupChecks()
	}
	s.render(w, r, "setup", data)
}

// setupCheck is one line of the wizard's review step.
type setupCheck struct {
	Title, Detail, Step string
	OK, Required        bool
}

func (s *Server) setupChecks() []setupCheck {
	c, keys := s.Config.Get(), s.App.Keys()
	debrid := keys["realdebrid"] || keys["torbox"]
	usenet := hasEnabledUsenet(c)
	_, active := s.App.Versions()
	src := "none yet"
	switch {
	case debrid && usenet:
		src = "debrid and Usenet"
	case debrid:
		src = "debrid"
	case usenet:
		src = "Usenet"
	}
	subs := "off"
	if c.Subs.Auto && c.Subs.AnyProvider() {
		subs = "automatic: " + strings.Join(c.Subs.Languages, ", ")
	}
	return []setupCheck{
		{"Plex", "Registered as " + c.Server.Name, "plex", true, true},
		{"Somewhere to stream from", "Sources: " + src, "sources", debrid || usenet, true},
		{"Usenet indexer", "Needed only with Usenet", "sources", !usenet || hasEnabledIndexer(c), usenet},
		{"TMDB key", "The catalogue and search", "metadata", keys["tmdb"], true},
		{"TVDB key", "Episode orders (optional)", "metadata", keys["tvdb"], false},
		{"Active Version", active, "versions", active != "", true},
		{"Subtitles", subs, "subtitles", c.Subs.Auto && c.Subs.AnyProvider(), false},
	}
}

// setupFinish checks the minimum (a TMDB key and somewhere to stream from)
// and leaves the wizard.
func (s *Server) setupFinish(w http.ResponseWriter, r *http.Request) {
	c := s.Config.Get()
	keys := s.App.Keys()
	switch {
	case !keys["tmdb"]:
		back(w, r, prefix+"/setup?step=metadata", "Add a TMDB key first: the catalogue comes from TMDB.")
		return
	case !keys["realdebrid"] && !keys["torbox"] && !hasEnabledUsenet(c):
		back(w, r, prefix+"/setup?step=sources", "Add a debrid account or a Usenet provider first.")
		return
	case hasEnabledUsenet(c) && !hasEnabledIndexer(c):
		back(w, r, prefix+"/setup?step=sources", "Usenet needs at least one Newznab indexer.")
		return
	}
	if err := s.Config.Update(func(c *config.Config) error { c.SetupDone = true; return nil }); err != nil {
		back(w, r, prefix+"/setup?step=review", err.Error())
		return
	}
	back(w, r, prefix+"/", "Clyde Instant is set up. Open any Plex app and pick this server.")
}
