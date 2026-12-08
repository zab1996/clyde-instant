package webui

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Signing in: Plex PIN sign-in, sessions and the owner check.

// The UI's plex.tv identity. The PIN request, the poll and the auth page's
// context must all name the same product, or app.plex.tv refuses the PIN
// ("We were unable to complete this request").
const (
	webProduct = "Clyde Instant Web"
	webVersion = "0.1"
)

const (
	prefix        = "/instant"
	sessionCookie = "clydeinstant_session"
	pinCookie     = "clydeinstant_pin"
	sessionTTL    = 30 * 24 * time.Hour
)

// clientID is the UI's plex.tv identity for PIN sign-in. It must not be the
// server's machine id: a PIN's token belongs to the device that asked.
func (s *Server) clientID() string {
	sum := sha1.Sum([]byte(s.MachineID + "/webui"))
	return hex.EncodeToString(sum[:])
}

func randomID() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// sessionKey is what is stored for a session: a hash, so the sessions
// file cannot be used to sign in.
func sessionKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

// loadSessions restores sign-ins from SessionsPath, so a restart does not
// sign the owner out.
func (s *Server) loadSessions() {
	if s.SessionsPath == "" {
		return
	}
	raw, err := os.ReadFile(s.SessionsPath)
	if err != nil {
		return
	}
	var saved map[string]time.Time
	if json.Unmarshal(raw, &saved) != nil {
		return
	}
	now := time.Now()
	for k, exp := range saved {
		if exp.After(now) {
			s.sessions[k] = exp
		}
	}
}

// saveSessionsLocked writes the live sessions (s.mu held).
func (s *Server) saveSessionsLocked() {
	if s.SessionsPath == "" {
		return
	}
	now := time.Now()
	for k, exp := range s.sessions {
		if !exp.After(now) {
			delete(s.sessions, k)
		}
	}
	raw, _ := json.Marshal(s.sessions)
	tmp := s.SessionsPath + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, s.SessionsPath)
	}
}

func (s *Server) newSession(w http.ResponseWriter) {
	id := randomID()
	s.mu.Lock()
	s.sessions[sessionKey(id)] = time.Now().Add(sessionTTL)
	s.saveSessionsLocked()
	s.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: id, Path: prefix, HttpOnly: true,
		SameSite: http.SameSiteLaxMode, MaxAge: int(sessionTTL.Seconds())})
}

func (s *Server) signedIn(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := sessionKey(c.Value)
	exp, ok := s.sessions[key]
	if ok && time.Now().After(exp) {
		delete(s.sessions, key)
		return false
	}
	return ok
}

// sameOrigin blocks cross-site form posts.
func sameOrigin(r *http.Request) bool {
	src := r.Header.Get("Origin")
	if src == "" {
		src = r.Header.Get("Referer")
	}
	if src == "" {
		return false
	}
	u, err := url.Parse(src)
	return err == nil && u.Host == r.Host
}

func (s *Server) requireOwner(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.signedIn(r) {
			http.Redirect(w, r, prefix+"/login", http.StatusFound)
			return
		}
		if r.Method == http.MethodPost && !sameOrigin(r) {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if s.Config != nil && !s.Config.Get().SetupDone && r.Method == http.MethodGet &&
			!strings.HasPrefix(r.URL.Path, prefix+"/setup") {
			http.Redirect(w, r, prefix+"/setup", http.StatusFound)
			return
		}
		h(w, r)
	})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.mu.Lock()
		delete(s.sessions, sessionKey(c.Value))
		s.saveSessionsLocked()
		s.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: prefix, MaxAge: -1})
	http.Redirect(w, r, prefix+"/login", http.StatusFound)
}

func (s *Server) plexTV(ctx context.Context, method, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, method, "https://plex.tv"+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Client-Identifier", s.clientID())
	req.Header.Set("X-Plex-Product", webProduct)
	req.Header.Set("X-Plex-Version", webVersion)
	req.Header.Set("X-Plex-Platform", "Web")
	req.Header.Set("X-Plex-Device-Name", webProduct)
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("plex.tv %s: HTTP %d", path, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if s.signedIn(r) {
		http.Redirect(w, r, prefix+"/", http.StatusFound)
		return
	}
	s.render(w, r, "login", map[string]any{"Error": r.URL.Query().Get("error"),
		"Unclaimed": s.Claimed != nil && !s.Claimed()})
}

func (s *Server) loginStart(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "cross-site request refused", http.StatusForbidden)
		return
	}
	var pin struct {
		ID   int    `json:"id"`
		Code string `json:"code"`
	}
	if err := s.plexTV(r.Context(), http.MethodPost, "/api/v2/pins?strong=true", &pin); err != nil {
		slog.Warn("plex pin", "err", err)
		http.Redirect(w, r, prefix+"/login?error=plex.tv+unreachable", http.StatusFound)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: pinCookie, Value: strconv.Itoa(pin.ID) + ":" + pin.Code, Path: prefix + "/login",
		HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 600})
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" { // a reverse proxy's word
		scheme = "https"
	}
	forward := scheme + "://" + r.Host + prefix + "/login/done"
	q := url.Values{"clientID": {s.clientID()}, "code": {pin.Code}, "forwardUrl": {forward},
		"context[device][product]": {webProduct}, "context[device][version]": {webVersion},
		"context[device][platform]": {"Web"}, "context[device][deviceName]": {webProduct}}
	http.Redirect(w, r, "https://app.plex.tv/auth#?"+q.Encode(), http.StatusFound)
}

func (s *Server) loginDone(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(pinCookie)
	if err != nil {
		http.Redirect(w, r, prefix+"/login?error=sign-in+expired", http.StatusFound)
		return
	}
	id, code, _ := strings.Cut(c.Value, ":")
	var pin struct {
		AuthToken string `json:"authToken"`
	}
	// The poll must carry the PIN's code, from the same client id.
	if err := s.plexTV(r.Context(), http.MethodGet, "/api/v2/pins/"+url.PathEscape(id)+"?code="+url.QueryEscape(code), &pin); err != nil || pin.AuthToken == "" {
		http.Redirect(w, r, prefix+"/login?error=sign-in+not+finished", http.StatusFound)
		return
	}
	if s.Claimed != nil && !s.Claimed() {
		if err := s.Claim(r.Context(), pin.AuthToken); err != nil {
			slog.Warn("claiming the server failed", "err", err)
			http.Redirect(w, r, prefix+"/login?error="+url.QueryEscape("claiming the server failed: "+err.Error()), http.StatusFound)
			return
		}
	}
	ok, err := s.Authorize(r.Context(), pin.AuthToken)
	if err != nil || !ok {
		http.Redirect(w, r, prefix+"/login?error=that+account+does+not+own+this+server", http.StatusFound)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: pinCookie, Value: "", Path: prefix + "/login", MaxAge: -1})
	s.newSession(w)
	http.Redirect(w, r, prefix+"/", http.StatusFound)
}
