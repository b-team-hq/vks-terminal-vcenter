// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/identity"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/tokens"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/wcp"
)

// Direct sign-in: the terminal for the users of vSphere Namespaces, who have no privilege in
// vCenter and so no vSphere Client session to show. They open the page at App.DirectAddress
// (the link in their vSphere Namespace names it; see package signpost) and sign in to the
// Supervisor with their user name and password, as they do in the Local Consumption Interface.
//
// Who the user is: the Supervisor says, in the token it returns for the password. What lets the
// user in, in place of the vCenter privilege: the Supervisor answers, with the user's own token,
// that the user may list the VKS clusters of at least one vSphere Namespace. The server asks again
// every minute, and a user who lost a vSphere Namespace they had is signed out, which ends their
// terminals and deletes their toolbox pod.
//
// The answer to a sign-in carries a session id, which the page sends with each later call in the
// X-VKS-Terminal-Session header. It stands for the user for as long as the user is signed in
// here, and no longer. The page keeps it in memory only: reloading the page asks for the password
// again, and goes back to the same shell.

const (
	// DirectHeader carries a direct session's id.
	DirectHeader = "X-VKS-Terminal-Session"
	// MaxDirectSignIns is how many direct sign-ins may talk to the Supervisor at once: anyone who
	// reaches the server can send a made-up user name and password.
	MaxDirectSignIns = 16
	// MaxDirectUsers is how many users may be signed in directly at once. Each has a toolbox pod in
	// the service's vSphere Namespace, with limits of 2 CPUs and 2 GiB of memory.
	MaxDirectUsers = 50
)

// directUser is the user of a request that carries a direct session, or that carries no
// vSphere Client session where direct sign-in is on. handled is false for a request that is the
// vSphere Client's to check. It writes the error itself.
func (a *App) directUser(w http.ResponseWriter, r *http.Request) (u identity.User, ok, handled bool) {
	if a.DirectAddress == "" {
		return identity.User{}, false, false
	}
	id := r.Header.Get(DirectHeader)
	if id == "" && r.Header.Get("X-VC-Session") != "" {
		return identity.User{}, false, false
	}
	if name, ok := a.Store.SessionUser(id); ok {
		return identity.User{Name: name}, true, true
	}
	writeJSON(w, http.StatusUnauthorized, apiError{"Sign in to open a terminal.", "direct"})
	return identity.User{}, false, true
}

// directSignin signs a user in to the Supervisor with the user name and password they typed, and
// answers with their session: POST /api/direct/signin {"user": ..., "password": base64}. The
// password is handled as signin handles it: decoded into bytes that are cleared, never logged or
// stored.
func (a *App) directSignin(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 8<<10))
	defer clear(body)
	var in struct {
		User     string `json:"user"`
		Password []byte `json:"password"`
	}
	bad := err != nil || json.Unmarshal(body, &in) != nil
	defer clear(in.Password)
	if a.DirectAddress == "" {
		writeJSON(w, http.StatusNotFound, apiError{"Open VKS Terminal from the vSphere Client.", "session"})
		return
	}
	typed := strings.TrimSpace(in.User)
	switch {
	case bad || typed == "" || len(in.Password) == 0:
		writeJSON(w, http.StatusBadRequest, apiError{"Enter your user name and your password.", "direct"})
		return
	case !userName(typed):
		// A colon would end the user name early where the Supervisor reads it (HTTP Basic).
		writeJSON(w, http.StatusBadRequest, apiError{"That is not a user name: enter it as user@domain.", "direct"})
		return
	}
	select {
	case a.directSlots() <- struct{}{}:
		defer func() { <-a.directSlots() }()
	case <-r.Context().Done():
		return
	}
	// Counted apart from the sign-ins of the vSphere Client's users, and by the name as it was
	// typed: nobody has said yet who this is, and whoever reaches the server can type any name.
	done, allowed := a.directTries.start(strings.ToLower(typed), time.Now())
	if !allowed {
		writeJSON(w, http.StatusTooManyRequests, apiError{"Too many failed sign-ins: wait five minutes.", "direct"})
		return
	}
	t, err := a.WCP.Login(r.Context(), typed, in.Password)
	done(errors.Is(err, wcp.ErrUnauthorized))
	switch {
	case errors.Is(err, wcp.ErrUnauthorized):
		// Without the name that was typed: it is whatever someone put in the field, a password
		// typed into the wrong one included.
		log.Printf("a direct sign-in was refused by the Supervisor")
		writeJSON(w, http.StatusUnauthorized, apiError{"The Supervisor refused that user name and password.", "direct"})
		return
	case err != nil:
		log.Printf("a direct sign-in failed: %v", err)
		writeJSON(w, http.StatusBadGateway, apiError{err.Error(), ""})
		return
	}
	// The Supervisor's name for the user, not the one typed: the same user however it was typed.
	name := t.Subject
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	can, _, complete := a.reach(ctx, t, nil)
	switch {
	case len(can) == 0 && complete:
		log.Printf("direct sign-in for %s: no vSphere Namespace", name)
		writeJSON(w, http.StatusForbidden, apiError{name + " has no vSphere Namespace on this Supervisor, which VKS Terminal requires.", "access"})
		return
	case len(can) == 0:
		log.Printf("direct sign-in for %s: could not check their vSphere Namespaces", name)
		writeJSON(w, http.StatusBadGateway, apiError{"Could not check your vSphere Namespaces with the Supervisor: try again.", ""})
		return
	}
	if _, signedIn := a.Store.Get(name); !signedIn && len(a.Store.Direct()) >= MaxDirectUsers {
		log.Printf("direct sign-in for %s: %d users are signed in already", name, MaxDirectUsers)
		writeJSON(w, http.StatusServiceUnavailable, apiError{"Too many users have a terminal open right now: try again later.", ""})
		return
	}
	a.Store.Put(name, t)
	id := a.Store.NewSession(name, can)
	log.Printf("signed in %s directly until %s: %d vSphere Namespace(s)", name, t.Expires.UTC().Format(time.RFC3339), len(can))
	writeJSON(w, http.StatusOK, struct {
		sessionInfo
		Session string `json:"session"`
	}{a.info(identity.User{Name: name}), id})
}

// userName reports whether s can be a user name for the Supervisor's sign-in: no colon, which
// would end it early there, no control character, and not long.
func userName(s string) bool {
	return len(s) <= 256 && !strings.ContainsFunc(s, func(r rune) bool { return r == ':' || r < ' ' || r == 0x7f })
}

// MaxDirectNames is how many user names can have a failed direct sign-in on record at once: more
// are refused until the earlier ones are five minutes old.
const MaxDirectNames = 4096

// tries counts the failed direct sign-ins of each user name that was typed, as tokens.Store counts
// those of the vSphere Client's users: tokens.FailedLimit in tokens.FailedWindow, those under way
// included. It forgets a name once it has none left, so that made-up names do not pile up.
type tries struct {
	mu     sync.Mutex
	failed map[string][]time.Time
	trying map[string]int
}

// start begins a sign-in for a name, if it may try now. The caller must call done once, with
// whether the sign-in failed.
func (t *tries) start(name string, now time.Time) (done func(failed bool), ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.failed == nil {
		t.failed, t.trying = map[string][]time.Time{}, map[string]int{}
	}
	for n, at := range t.failed {
		if at = slices.DeleteFunc(at, func(at time.Time) bool { return now.Sub(at) >= tokens.FailedWindow }); len(at) == 0 {
			delete(t.failed, n)
		} else {
			t.failed[n] = at
		}
	}
	if len(t.failed[name])+t.trying[name] >= tokens.FailedLimit {
		return nil, false
	}
	if _, known := t.failed[name]; !known && t.trying[name] == 0 && len(t.failed)+len(t.trying) >= MaxDirectNames {
		return nil, false
	}
	t.trying[name]++
	var once sync.Once
	return func(failed bool) {
		once.Do(func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.trying[name]--; t.trying[name] <= 0 {
				delete(t.trying, name)
			}
			if failed {
				t.failed[name] = append(t.failed[name], time.Now())
			}
		})
	}, true
}

func (a *App) directSlots() chan struct{} {
	a.directOnce.Do(func() { a.direct = make(chan struct{}, MaxDirectSignIns) })
	return a.direct
}

// reach asks the Supervisor, with the user's own token, which vSphere Namespaces the user can use:
// those it lists for the user, and those in known (what an earlier call found), in which the user
// may list VKS clusters. can holds the ones it said yes for, cannot the ones it refused (403).
// complete is false if anything could not be read: that is neither a yes nor a no.
func (a *App) reach(ctx context.Context, tok wcp.Token, known []string) (can, cannot []string, complete bool) {
	complete = true
	ask := map[string]bool{}
	for _, ns := range known {
		ask[ns] = true
	}
	if all, err := a.WCP.Namespaces(ctx, tok); err != nil {
		complete = false
	} else {
		for _, ns := range all {
			if !systemNamespace(ns) {
				ask[ns] = true
			}
		}
	}
	names := make([]string, 0, len(ask))
	for ns := range ask {
		names = append(names, ns)
	}
	user := a.Kube.As(tok.Value)
	var mu sync.Mutex
	parallel(names, 4, func(ns string) {
		err := user.Do(ctx, "GET", "/apis/cluster.x-k8s.io/v1beta1/namespaces/"+url.PathEscape(ns)+"/clusters?limit=1", nil, nil)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case err == nil:
			can = append(can, ns)
		case isForbidden(err):
			cannot = append(cannot, ns)
		default:
			complete = false
		}
	})
	sort.Strings(can)
	sort.Strings(cannot)
	return can, cannot, complete
}

// CheckDirect asks again what every directly signed-in user can use. A user who lost a vSphere
// Namespace they had is signed out: their terminals end and their toolbox pod, which holds tokens
// for that vSphere Namespace's clusters, is deleted. Signing in again gives a toolbox with what
// they have now. Only an answer signs anyone out: what cannot be read changes nothing.
func (a *App) CheckDirect(ctx context.Context) {
	for _, name := range a.Store.Direct() {
		tok, ok := a.Store.Get(name)
		if !ok {
			continue
		}
		had := a.Store.Reach(name)
		one, cancel := context.WithTimeout(ctx, 30*time.Second)
		can, cannot, _ := a.reach(one, tok, had)
		cancel()
		var lost []string
		for _, ns := range had {
			if slices.Contains(cannot, ns) {
				lost = append(lost, ns)
			}
		}
		if len(lost) > 0 {
			which := "vSphere Namespace " + lost[0]
			if len(lost) > 1 {
				which = fmt.Sprintf("%d vSphere Namespaces (%s)", len(lost), strings.Join(lost, ", "))
			}
			a.signOutLogged(ctx, name, "lost access to "+strings.Join(lost, ", "),
				"Your access to "+which+" has ended, so you are signed out and your toolbox pod is deleted with its files: "+
					"sign in again for a terminal with the access you have now.")
			continue
		}
		// What was had and could not be read this time is still had.
		for _, ns := range had {
			if !slices.Contains(can, ns) {
				can = append(can, ns)
			}
		}
		sort.Strings(can)
		a.Store.SetReach(name, tok.Value, can)
	}
}
