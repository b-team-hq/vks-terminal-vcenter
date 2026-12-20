// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package tokens holds the signed-in users' tokens, for the Supervisor and their VKS clusters, in
// memory only: a restart signs everyone out. It also issues the one-time tickets that open a terminal connection, and limits
// failed sign-ins.
package tokens

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/toolbox"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/wcp"
)

const (
	// MinValid is how long a token must still be valid to be used.
	MinValid = time.Minute
	// TicketValid is how long a terminal ticket may wait to be used.
	TicketValid = time.Minute
	// FailedLimit sign-in failures in FailedWindow lock a user's sign-in for the rest of it.
	FailedLimit  = 5
	FailedWindow = 5 * time.Minute
)

// Store is safe for concurrent use.
type Store struct {
	now func() time.Time

	mu      sync.Mutex
	users   map[string]*user
	tickets map[string]ticket
	nextID  uint64
}

type user struct {
	signIn SignIn
	failed []time.Time
	trying int // sign-ins under way
	setup  Setup
	// active is when the user last signed in, opened a terminal or typed in one.
	active time.Time
	// terminals closes each of the user's open terminal connections, with a reason.
	terminals map[uint64]func(reason string)
	// pod serializes what writes tokens into the user's toolbox pod (a setup) with what removes
	// them (a sign-out), so that a setup under way when the user signs out cannot write the old
	// tokens back afterwards.
	pod sync.Mutex
}

// SignIn is what a sign-in got the user. The server has the password only during the sign-in, so
// what that could not get stays missing until the user signs in again.
type SignIn struct {
	wcp.Token // for the Supervisor
	// Access is what the user's toolbox pod is given, with the tokens.
	Access toolbox.Access
	// Missed says what the sign-in could not get. It has no Text if it got everything.
	Missed Note
	// Known has the UIDs of the VKS clusters that the sign-in, or one before it, dealt with: the user
	// has a token for them, or has been told why not. Any other cluster is new to the user.
	Known map[string]bool
}

// Note is something to tell the user: a short line, and what it opens to.
type Note struct {
	Text    string
	Details []string
}

type ticket struct {
	user    string
	expires time.Time
}

// Setup records what a user's toolbox pod was last given.
type Setup struct {
	PodUID string
	// Session is the Digest of the Supervisor token of the sign-in it was made from: the store
	// keeps no second copy of the token.
	Session string
}

// New returns an empty store. now may be nil.
func New(now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{now: now, users: map[string]*user{}, tickets: map[string]ticket{}}
}

func key(name string) string { return strings.ToLower(name) }

func (s *Store) entry(name string) *user {
	u := s.users[key(name)]
	if u == nil {
		u = &user{}
		s.users[key(name)] = u
	}
	return u
}

// Put keeps what a user's sign-in got, in place of an earlier one.
func (s *Store) Put(name string, in SignIn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.entry(name)
	u.signIn, u.failed, u.active = in, nil, s.now()
}

// Get returns what a user's sign-in got, if its Supervisor token is valid for MinValid more. The
// caller must not change it.
func (s *Store) Get(name string) (SignIn, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[key(name)]
	if u == nil || u.signIn.Value == "" || u.signIn.Expires.Sub(s.now()) < MinValid {
		return SignIn{}, false
	}
	return u.signIn, true
}

// Delete forgets a user's sign-in and setup. It returns the closers of the user's open terminals
// (see Track), which the caller should call once it holds no lock.
func (s *Store) Delete(name string) []func(reason string) {
	closers, _ := s.deleteIf(name, func(*user) bool { return true })
	return closers
}

// DeleteIdle is Delete for a user whom Idle named, if it still would: ok is false, and nothing
// changes, if the user has done something or signed in again since.
func (s *Store) DeleteIdle(name string, d time.Duration) (closers []func(reason string), ok bool) {
	return s.deleteIf(name, func(u *user) bool { return s.idle(u, d) })
}

// DeleteExpired is Delete for a user whom Expired named, if it still would: ok is false, and
// nothing changes, if the user has signed in again since.
func (s *Store) DeleteExpired(name string) (closers []func(reason string), ok bool) {
	return s.deleteIf(name, s.expired)
}

// deleteIf deletes a user for whom due holds, with no change to the user in between.
func (s *Store) deleteIf(name string, due func(*user) bool) (closers []func(reason string), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[key(name)]
	if u == nil || !due(u) {
		return nil, false
	}
	u.signIn, u.setup = SignIn{}, Setup{}
	for _, c := range u.terminals {
		closers = append(closers, c)
	}
	return closers, true
}

// idle: the user is signed in and has done nothing for d or longer. The caller holds s.mu.
func (s *Store) idle(u *user, d time.Duration) bool {
	return u.signIn.Value != "" && s.now().Sub(u.active) >= d
}

// expired: the user's token is still kept but no longer usable (see Get). The caller holds s.mu.
func (s *Store) expired(u *user) bool {
	return u.signIn.Value != "" && u.signIn.Expires.Sub(s.now()) < MinValid
}

// Touch records that the user did something: opened a terminal or typed in one.
func (s *Store) Touch(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.users[key(name)]; u != nil {
		u.active = s.now()
	}
}

// Idle returns the signed-in users who have done nothing for d or longer (see Touch).
func (s *Store) Idle(d time.Duration) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for name, u := range s.users {
		if s.idle(u, d) {
			names = append(names, name)
		}
	}
	return names
}

// Expired returns the users whose token is still kept but no longer usable (see Get): their
// sign-in has run out.
func (s *Store) Expired() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for name, u := range s.users {
		if s.expired(u) {
			names = append(names, name)
		}
	}
	return names
}

// Track records an open terminal connection of the user's: Delete hands back its closer, so that
// signing out ends it. Call untrack when the connection ends.
func (s *Store) Track(name string, closer func(reason string)) (untrack func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.entry(name)
	if u.terminals == nil {
		u.terminals = map[uint64]func(string){}
	}
	s.nextID++
	id := s.nextID
	u.terminals[id] = closer
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(u.terminals, id)
	}
}

// LockPod holds the user's toolbox pod for writing or removing tokens (see user.pod) until unlock
// is called.
func (s *Store) LockPod(name string) (unlock func()) {
	s.mu.Lock()
	u := s.entry(name)
	s.mu.Unlock()
	u.pod.Lock()
	return u.pod.Unlock
}

// Attempt starts a sign-in for a user, if they may try now: fewer than FailedLimit failures in
// FailedWindow, counting the sign-ins still under way as failures, so that parallel tries cannot
// get past the limit. The caller must call done once, with whether the sign-in failed.
func (s *Store) Attempt(name string) (done func(failed bool), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.entry(name)
	u.failed = recent(u.failed, s.now())
	if len(u.failed)+u.trying >= FailedLimit {
		return nil, false
	}
	u.trying++
	var once sync.Once
	return func(failed bool) {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			u.trying--
			if failed {
				u.failed = append(recent(u.failed, s.now()), s.now())
			}
		})
	}, true
}

func recent(ts []time.Time, now time.Time) []time.Time {
	var out []time.Time
	for _, t := range ts {
		if now.Sub(t) < FailedWindow {
			out = append(out, t)
		}
	}
	return out
}

// Setup returns what the user's pod was last given.
func (s *Store) Setup(name string) Setup {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.users[key(name)]; u != nil {
		return u.setup
	}
	return Setup{}
}

// Digest names a Supervisor token without holding it, for Setup.Session.
func Digest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// SetSetup records what the user's pod was given.
func (s *Store) SetSetup(name string, st Setup) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entry(name).setup = st
}

// CommitSetup records that the user's pod podUID was given what the sign-in with token got, only if
// token is still the user's current token: a sign-out (or a new sign-in) since the setup read it
// keeps the setup from being recorded. It reports whether it recorded it.
func (s *Store) CommitSetup(name, token, podUID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[key(name)]
	if u == nil || token == "" || u.signIn.Value != token {
		return false
	}
	u.setup = Setup{PodUID: podUID, Session: Digest(token)}
	return true
}

// Ticket issues a one-time ticket for a user's terminal connection.
func (s *Store) Ticket(name string) string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	t := base64.RawURLEncoding.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, v := range s.tickets {
		if now.After(v.expires) {
			delete(s.tickets, k)
		}
	}
	s.tickets[t] = ticket{user: name, expires: now.Add(TicketValid)}
	return t
}

// Redeem returns the user a ticket was issued to, once.
func (s *Store) Redeem(t string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.tickets[t]
	delete(s.tickets, t)
	if !ok || s.now().After(v.expires) {
		return "", false
	}
	return v.user, true
}
