package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/zab1996/clyde-instant/internal/stream"
	"net/http"
	"strings"

	"github.com/zab1996/clyde-instant/internal/check"
	"github.com/zab1996/clyde-instant/internal/config"
	"github.com/zab1996/clyde-instant/internal/lang"
	"github.com/zab1996/clyde-instant/internal/scrape"
	"github.com/zab1996/clyde-instant/internal/subtitles"
)

// The Test buttons: each tries the values in its form.

// testAction runs a Test button against the values in its form, falling
// back to the saved secret when a password or key field was left empty.
func (s *Server) testAction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c := s.Config.Get()
	var msg string
	var err error
	switch r.FormValue("kind") {
	case "key":
		name := r.FormValue("name")
		v := strings.TrimSpace(r.FormValue("value"))
		if v == "" {
			v = c.Keys[name]
		}
		msg, err = check.Key(ctx, name, v)
	case "usenet":
		var p config.UsenetProvider
		if p, err = usenetFromForm(r); err == nil {
			for _, x := range c.Usenet {
				if x.ID == r.FormValue("id") && p.Password == "" {
					p.Password = x.Password
				}
			}
			msg, err = check.Usenet(ctx, p)
		}
	case "subtitles":
		o := keepSubSecrets(subsFromForm(r), c.Subs, r)
		msg, err = testOpenSubtitles(ctx, o)
	case "scraper":
		sc := scraperFromForm(r)
		for _, x := range c.ScraperList() {
			if x.ID == r.FormValue("id") {
				if sc.URL == "" {
					sc.URL = x.URL
				}
				if sc.APIKey == "" {
					sc.APIKey = x.APIKey
				}
			}
		}
		sc.Enabled = true
		msg, err = testScraper(ctx, sc)
	case "subdl", "subsource", "gestdown", "tvsubtitles":
		o := keepSubSecrets(subsFromForm(r), c.Subs, r)
		msg, err = testSubtitleProvider(ctx, r.FormValue("kind"), o)
	case "encoder":
		msg, err = stream.TestEncoder(ctx, r.FormValue("video_encoder"))
	case "indexer":
		ix := indexerFromForm(r)
		for _, x := range c.Indexers {
			if x.ID == r.FormValue("id") && ix.APIKey == "" {
				ix.APIKey = x.APIKey
			}
		}
		msg, err = check.Newznab(ctx, ix)
	default:
		err = errors.New("unknown test")
	}
	out := map[string]any{"ok": err == nil, "message": msg}
	if err != nil {
		out["message"] = err.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// testScraper searches one well-known film to prove the scraper answers.
func testScraper(ctx context.Context, sc config.Scraper) (string, error) {
	src := scrape.FromConfig(sc.Type, sc.Name, sc.URL, sc.APIKey)
	if src == nil {
		return "", errors.New("unknown scraper type")
	}
	if sc.Type == "nyaa" {
		rs, err := src.(scrape.NyaaSource).Nyaa(ctx, "Frieren")
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Nyaa answered: %d releases for Frieren (used for anime only)", len(rs)), nil
	}
	rs, err := src.Search(ctx, scrape.Query{IMDbID: "tt0133093", Title: "The Matrix", Year: 1999})
	if err != nil {
		return "", err
	}
	if len(rs) == 0 {
		return "", errors.New("answered, but found nothing for The Matrix (1999)")
	}
	return fmt.Sprintf("%s answered: %d releases for The Matrix (1999)", src.Name(), len(rs)), nil
}

// testOpenSubtitles signs in to opensubtitles.org and searches a film.
func testOpenSubtitles(ctx context.Context, o config.Subtitles) (string, error) {
	user, pass := o.OrgLogin()
	if user == "" {
		return "", errors.New("enter your OpenSubtitles username and password")
	}
	en, _ := lang.Find("en")
	p := &subtitles.OpenSubtitlesOrg{Username: user, Password: pass}
	if err := p.SignIn(ctx); err != nil {
		return "", err
	}
	cs, err := p.Search(ctx, subtitles.Query{IMDbID: "tt0133093", Title: "The Matrix", Year: 1999}, en)
	if err != nil {
		return "", err
	}
	if len(cs) == 0 {
		return "", fmt.Errorf("signed in as %s, but no English subtitles came back for The Matrix", user)
	}
	// Signing in is not enough: without VIP, opensubtitles.org answers
	// every download with a notice. One download (of the daily allowance)
	// shows it.
	if _, err := cs[0].Download(ctx); err != nil {
		if errors.Is(err, subtitles.ErrVIPOnly) {
			return "", fmt.Errorf("signed in as %s, but opensubtitles.org sent its 'become VIP' notice instead of a subtitle: it only gives subtitles to apps for VIP accounts. Turn on SubSource or SubDL below (free keys) instead", user)
		}
		return "", fmt.Errorf("signed in as %s and found %d English subtitles for The Matrix, but the download failed: %v", user, len(cs), err)
	}
	return fmt.Sprintf("Signed in as %s: %d English subtitles for The Matrix, and one downloaded", user, len(cs)), nil
}

// testSubtitleProvider searches one well-known film (or, for Gestdown, an
// episode) to prove the provider answers and accepts the key.
func testSubtitleProvider(ctx context.Context, kind string, o config.Subtitles) (string, error) {
	en, _ := lang.Find("en")
	q := subtitles.Query{IMDbID: "tt0133093", Title: "The Matrix", Year: 1999}
	var p subtitles.Provider
	switch kind {
	case "subdl":
		if o.SubDLKey == "" {
			return "", errors.New("paste a SubDL key first")
		}
		p = &subtitles.SubDL{Key: o.SubDLKey}
	case "subsource":
		if o.SubSourceKey == "" {
			return "", errors.New("paste a SubSource key first")
		}
		p = &subtitles.SubSource{Key: o.SubSourceKey}
	case "tvsubtitles":
		p = &subtitles.TVsubtitles{}
		q = subtitles.Query{IMDbID: "tt0903747", Title: "Breaking Bad", Year: 2008, Season: 1, Episode: 1}
	default:
		p = &subtitles.Gestdown{}
		q = subtitles.Query{IMDbID: "tt0903747", TVDBID: 81189, Title: "Breaking Bad", Season: 1, Episode: 1}
	}
	cs, err := p.Search(ctx, q, en)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s answered: %d English subtitles for %s", p.Name(), len(cs), q.Title), nil
}
