// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package tokens holds the signed-in users' Supervisor tokens, in memory only: a restart signs
// everyone out. It also issues the one-time tickets that open a terminal connection and the direct
// sessions of users who signed in outside the vSphere Client, and limits failed sign-ins.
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
	// MaxSessions is how many direct sessions (see NewSession) a user may have: a new one ends the
	// oldest.
	MaxSessions = 8
)

// Store is safe for concurrent use.
type Store struct {
	now func() time.Time

	mu      sync.Mutex
	users   map[string]*user
	tickets map[string]ticket
	// sessions are the direct sessions, by their id: the name of the user each was issued to.
	sessions map[string]string
	nextID   uint64
}

type user struct {
	token  wcp.Token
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
	// sessions are the ids of the user's direct sessions, oldest first: the user signed in with a
	// user name and password, not through the vSphere Client.
	sessions []string
	// reach is the vSphere Namespaces a user with direct sessions could use when last checked.
	reach []string
}

type ticket struct {
	user    string
	expires time.Time
}

// Setup records what a user's toolbox pod was last given.
type Setup struct {
	PodUID string
	// Session is the Digest of the Supervisor token it was made from: the store keeps no second
	// copy of the token.
	Session string
	Written time.Time
	// Access is what the pod's kubeconfig names, without the tokens: a later setup that cannot
	// read some of it keeps those entries, and the pod's tokens for them.
	Access toolbox.Access
}

// New returns an empty store. now may be nil.
func New(now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{now: now, users: map[string]*user{}, tickets: map[string]ticket{}, sessions: map[string]string{}}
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

// Put keeps a user's Supervisor token.
func (s *Store) Put(name string, t wcp.Token) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.entry(name)
	u.token, u.failed, u.active = t, nil, s.now()
}

// Get returns a user's Supervisor token, if it is valid for MinValid more.
func (s *Store) Get(name string) (wcp.Token, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[key(name)]
	if u == nil || u.token.Value == "" || u.token.Expires.Sub(s.now()) < MinValid {
		return wcp.Token{}, false
	}
	return u.token, true
}

// Delete forgets a user's token, setup and direct sessions. It returns the closers of the user's
// open terminals (see Track), which the caller should call once it holds no lock.
func (s *Store) Delete(name string) []func(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[key(name)]
	if u == nil {
		return nil
	}
	u.token, u.setup = wcp.Token{}, Setup{}
	for _, id := range u.sessions {
		delete(s.sessions, id)
	}
	u.sessions, u.reach = nil, nil
	var closers []func(string)
	for _, c := range u.terminals {
		closers = append(closers, c)
	}
	return closers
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
		if u.token.Value != "" && s.now().Sub(u.active) >= d {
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
		if u.token.Value != "" && u.token.Expires.Sub(s.now()) < MinValid {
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

// NewSession issues a direct session to a signed-in user: an id that stands for the user on later
// requests, for as long as the user stays signed in (see SessionUser). reach is the vSphere
// Namespaces the user can use now (see Reach). A user's sessions beyond MaxSessions end, oldest
// first.
func (s *Store) NewSession(name string, reach []string) string {
	id := random()
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.entry(name)
	u.sessions = append(u.sessions, id)
	for len(u.sessions) > MaxSessions {
		delete(s.sessions, u.sessions[0])
		u.sessions = u.sessions[1:]
	}
	u.reach = append([]string(nil), reach...)
	s.sessions[id] = name
	return id
}

// SessionUser returns the user a direct session was issued to, while that user is signed in (see
// Get).
func (s *Store) SessionUser(id string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	name, ok := s.sessions[id]
	if !ok {
		return "", false
	}
	u := s.users[key(name)]
	if u == nil || u.token.Value == "" || u.token.Expires.Sub(s.now()) < MinValid {
		return "", false
	}
	return name, true
}

// Direct returns the signed-in users who have a direct session.
func (s *Store) Direct() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for _, u := range s.users {
		if u.token.Value != "" && len(u.sessions) > 0 {
			names = append(names, s.sessions[u.sessions[0]])
		}
	}
	return names
}

// Reach returns the vSphere Namespaces a user with direct sessions could use when last checked.
func (s *Store) Reach(name string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.users[key(name)]; u != nil {
		return append([]string(nil), u.reach...)
	}
	return nil
}

// SetReach records the vSphere Namespaces the user can use, only if token is still the user's
// current token: a check that began before the user signed out, or in again, records nothing.
func (s *Store) SetReach(name, token string, reach []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.users[key(name)]; u != nil && token != "" && u.token.Value == token && len(u.sessions) > 0 {
		u.reach = append([]string(nil), reach...)
	}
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

// CommitSetup records what the user's pod was given from token, only if token is still the user's
// current token: a sign-out (or a new sign-in) since the setup read it keeps the setup from being
// recorded. It reports whether it recorded it.
func (s *Store) CommitSetup(name, token string, st Setup) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.users[key(name)]
	if u == nil || token == "" || u.token.Value != token {
		return false
	}
	st.Session = Digest(token)
	u.setup = st
	return true
}

// random is 32 random bytes as text: a ticket, or a direct session's id.
func random() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// Ticket issues a one-time ticket for a user's terminal connection.
func (s *Store) Ticket(name string) string {
	t := random()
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
