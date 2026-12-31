package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"github.com/zab1996/clyde-instant/internal/pms"
	"log/slog"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zab1996/clyde-instant/internal/fsutil"
	"github.com/zab1996/clyde-instant/internal/plextv"
	"github.com/zab1996/clyde-instant/internal/webui"
)

// state is what Clyde Instant keeps between runs. It holds the server's plex.tv
// token, so it is written owner-only.
type state struct {
	MachineID     string `json:"machine_id"`
	ServerToken   string `json:"server_token,omitempty"`
	OwnerID       int64  `json:"owner_id,omitempty"`
	OwnerUsername string `json:"owner_username,omitempty"`
}

// loadState reads the state file; a new install gets a machine id.
func loadState(path string) (*state, error) {
	st := &state{}
	if err := fsutil.ReadJSON(path, st); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if st.MachineID != "" {
		return st, nil
	}
	b := make([]byte, 20)
	rand.Read(b)
	st.MachineID = hex.EncodeToString(b)
	return st, fsutil.WriteJSON(path, st)
}

// owner holds the claim state, which changes once when setup claims the
// server.
type owner struct {
	path string
	tv   *plextv.Client

	mu      sync.Mutex
	st      *state
	tokenOK time.Time // when plex.tv last accepted the server token

	sub     plextv.Subscription // the owner's Plex Pass, for the apps
	subNext time.Time           // when to read it again
	subBusy bool

	hooks   []string  // the owner's webhooks, as last read
	hooksAt time.Time // when that was
}

// The owner's webhooks are read again when a play starts, at most once a
// minute, and otherwise every ten minutes while something plays.
const (
	webhooksFresh = time.Minute
	webhooksKnown = 10 * time.Minute
)

// webhooks are the addresses the owner set on plex.tv for plays. When plex.tv
// cannot be asked, the ones known before still count.
func (o *owner) webhooks(ctx context.Context, fresh bool) ([]string, error) {
	maxAge := webhooksKnown
	if fresh {
		maxAge = webhooksFresh
	}
	o.mu.Lock()
	token, hooks, at := o.st.ServerToken, o.hooks, o.hooksAt
	o.mu.Unlock()
	if token == "" || time.Since(at) < maxAge {
		return hooks, nil
	}
	got, err := o.tv.Webhooks(ctx, token)
	at = time.Now()
	if err == nil {
		hooks = got
	} else {
		at = at.Add(webhooksFresh - webhooksKnown) // ask again in a minute, for any event
	}
	o.mu.Lock()
	o.hooks, o.hooksAt = hooks, at
	o.mu.Unlock()
	return hooks, err
}

// Plex Pass is read again every six hours, sooner after a failed read.
const (
	subscriptionEvery = 6 * time.Hour
	subscriptionRetry = 10 * time.Minute
)

// subscription is the owner's Plex Pass as last read from plex.tv, and
// starts a fresh read in the background when it is due. Until the first
// read it says no Plex Pass, as before.
func (o *owner) subscription() (bool, []string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.st.ServerToken != "" && !o.subBusy && time.Now().After(o.subNext) {
		o.subBusy = true
		go o.refreshSubscription(context.Background())
	}
	return o.sub.Active, o.sub.Features
}

func (o *owner) refreshSubscription(ctx context.Context) {
	token := o.get().ServerToken
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	sub, err := o.tv.Subscription(ctx, token)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.subBusy = false
	if err != nil {
		o.subNext = time.Now().Add(subscriptionRetry)
		slog.Warn("could not read the owner's Plex Pass from plex.tv", "err", err)
		return
	}
	if sub.Active != o.sub.Active || o.subNext.IsZero() {
		slog.Info("owner's Plex Pass", "active", sub.Active, "features", len(sub.Features))
	}
	o.sub, o.subNext = sub, time.Now().Add(subscriptionEvery)
}

// tokenCheckTTL is how long an accepted server token is not asked about
// again: the status and settings pages show it each time they open.
const tokenCheckTTL = 5 * time.Minute

// tokenAccepted reports whether plex.tv accepts the server token.
func (o *owner) tokenAccepted(ctx context.Context) bool {
	o.mu.Lock()
	token, at := o.st.ServerToken, o.tokenOK
	o.mu.Unlock()
	if token == "" {
		return false
	}
	if time.Since(at) < tokenCheckTTL {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if o.tv.CheckServerToken(ctx, token) != nil {
		return false
	}
	o.mu.Lock()
	o.tokenOK = time.Now()
	o.mu.Unlock()
	return true
}

func (o *owner) get() state {
	o.mu.Lock()
	defer o.mu.Unlock()
	return *o.st
}

func (o *owner) claimed() bool { return o.get().ServerToken != "" }

func (o *owner) claim(ctx context.Context, claimToken string) error {
	acct, err := o.tv.Claim(ctx, claimToken)
	if err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	// Save before anything else: a claim token works once, and plex.tv
	// only accepts the new server token a few seconds later.
	o.st.ServerToken, o.st.OwnerID, o.st.OwnerUsername = acct.Token, acct.ID, acct.Username
	if err := fsutil.WriteJSON(o.path, o.st); err != nil {
		return err
	}
	slog.Info("claimed by plex.tv account", "owner_id", acct.ID)
	return nil
}

// ownerOnly allows the server token and the owner's account (the web UI).
// Before the server is claimed nobody is authorised.
func (o *owner) ownerOnly(ctx context.Context, token string) (bool, error) {
	st := o.get()
	if st.ServerToken == "" {
		return false, nil
	}
	if token == st.ServerToken {
		return true, nil
	}
	id, err := o.tv.UserID(ctx, token)
	return err == nil && id != 0 && id == st.OwnerID, err
}

// authorize is who may use the server from Plex apps: the owner, the owner's
// Plex Home members, and the friends the server is shared with on plex.tv
// (each with their own watch history).
func (o *owner) authorize(ctx context.Context, token string) (bool, error) {
	if ok, err := o.ownerOnly(ctx, token); ok || err != nil {
		return ok, err
	}
	if f := o.friendByToken(ctx, token); f != nil {
		return true, nil
	}
	st := o.get()
	id, err := o.tv.UserID(ctx, token)
	if err != nil || id == 0 {
		return false, err
	}
	home, err := o.tv.HomeUsers(ctx, st.ServerToken)
	if err != nil {
		return false, err
	}
	if _, ok := home[id]; ok {
		return true, nil
	}
	// A friend's app may send their account token instead of the share's.
	return o.friendByID(ctx, id) != nil, nil
}

// friendByToken finds the share a token belongs to. An unknown token asks
// plex.tv again (at most once a minute), so a new share works right away.
func (o *owner) friendByToken(ctx context.Context, token string) *plextv.Friend {
	st := o.get()
	if st.ServerToken == "" || token == "" {
		return nil
	}
	for _, fresh := range []bool{false, true} {
		list, err := o.tv.Friends(ctx, st.ServerToken, fresh)
		if err != nil {
			slog.Warn("plex.tv friends", "err", err)
			return nil
		}
		for i := range list {
			if list[i].Token == token {
				return &list[i]
			}
		}
	}
	return nil
}

func (o *owner) friendByID(ctx context.Context, id int64) *plextv.Friend {
	st := o.get()
	if st.ServerToken == "" || id == 0 {
		return nil
	}
	list, err := o.tv.Friends(ctx, st.ServerToken, false)
	if err != nil {
		return nil
	}
	for i := range list {
		if list[i].ID == id {
			return &list[i]
		}
	}
	return nil
}

// shareFilters are the limits the owner set on a friend's share in Plex
// (movies, then TV); none for the owner and Plex Home.
func (o *owner) shareFilters(ctx context.Context, id int64) (movies, tv string) {
	if id == 0 || id == o.get().OwnerID {
		return "", ""
	}
	if f := o.friendByID(ctx, id); f != nil {
		return f.FilterMovies, f.FilterTV
	}
	return "", ""
}

// viewers are the accounts that may use the server: the owner first, then
// the Plex Home members and friends by name.
func (o *owner) viewers(ctx context.Context) ([]webui.Viewer, error) {
	st := o.get()
	if st.ServerToken == "" {
		return nil, nil
	}
	out := []webui.Viewer{{ID: strconv.FormatInt(st.OwnerID, 10), Name: st.OwnerUsername}}
	seen := map[int64]bool{st.OwnerID: true}
	home, err := o.tv.HomeUsers(ctx, st.ServerToken)
	for id, name := range home {
		if id != st.OwnerID {
			out = append(out, webui.Viewer{ID: strconv.FormatInt(id, 10), Name: name})
			seen[id] = true
		} else if name != "" {
			out[0].Name = name
		}
	}
	friends, ferr := o.tv.Friends(ctx, st.ServerToken, false)
	for _, f := range friends {
		if !seen[f.ID] {
			seen[f.ID] = true
			out = append(out, webui.Viewer{ID: strconv.FormatInt(f.ID, 10), Name: f.Name, Friend: true})
		}
	}
	sort.Slice(out[1:], func(i, j int) bool { return strings.ToLower(out[i+1].Name) < strings.ToLower(out[j+1].Name) })
	return out, errors.Join(err, ferr)
}

// account names plex.tv account id for the Dashboard and tells whether it
// owns the server. Names come from the cached Plex Home and share lists.
func (o *owner) account(ctx context.Context, id int64) pms.Account {
	st := o.get()
	if id == 0 || st.ServerToken == "" {
		return pms.Account{}
	}
	a := pms.Account{Owner: id == st.OwnerID}
	if a.Owner {
		a.Name, a.Username = st.OwnerUsername, st.OwnerUsername
	}
	if home, err := o.tv.HomeUsers(ctx, st.ServerToken); err == nil && home[id] != "" {
		a.Name = home[id]
		if u := o.tv.HomeUsername(id); u != "" {
			a.Username = u
		}
	}
	if a.Name == "" {
		if f := o.friendByID(ctx, id); f != nil {
			a.Name, a.Username, a.Thumb = f.Name, f.Username, f.Thumb
		}
	}
	return a
}

// viewer is the account a token belongs to; the server token is the owner.
func (o *owner) viewer(ctx context.Context, token string) int64 {
	st := o.get()
	if token == st.ServerToken {
		return st.OwnerID
	}
	if f := o.friendByToken(ctx, token); f != nil {
		return f.ID
	}
	if id, err := o.tv.UserID(ctx, token); err == nil {
		return id
	}
	return 0
}

// confirmServerToken waits for plex.tv to accept the server token. A real
// PMS sees 403 for a few seconds after claiming, then 200.
func confirmServerToken(ctx context.Context, tv *plextv.Client, token string) {
	var err error
	for range 20 {
		if err = tv.CheckServerToken(ctx, token); err == nil {
			slog.Info("plex.tv accepts the server token")
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
	slog.Warn("plex.tv still rejects the server token; Plex apps will say Not authorized", "err", err)
}
