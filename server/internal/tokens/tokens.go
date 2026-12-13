// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package tokens holds the signed-in users' Supervisor tokens, in memory only: a restart signs
// everyone out. It also issues the one-time tickets that open a terminal connection, and limits
// failed sign-ins.
package tokens

import (
	"crypto/rand"
	"encoding/base64"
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
}

type user struct {
	token  wcp.Token
	failed []time.Time
	trying int // sign-ins under way
	setup  Setup
}

type ticket struct {
	user    string
	expires time.Time
}

// Setup records what a user's toolbox pod was last given.
type Setup struct {
	PodUID  string
	Token   string // the Supervisor token it was made from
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

// Put keeps a user's Supervisor token.
func (s *Store) Put(name string, t wcp.Token) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.entry(name)
	u.token, u.failed = t, nil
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

// Delete forgets a user's token and setup.
func (s *Store) Delete(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.users[key(name)]; u != nil {
		u.token, u.setup = wcp.Token{}, Setup{}
	}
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

// SetSetup records what the user's pod was given.
func (s *Store) SetSetup(name string, st Setup) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entry(name).setup = st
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
