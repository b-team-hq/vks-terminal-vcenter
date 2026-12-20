// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package tokens

import (
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/wcp"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func TestTokens(t *testing.T) {
	c := &clock{time.Now()}
	s := New(c.now)
	if _, ok := s.Get("a@x"); ok {
		t.Fatal("token before Put")
	}
	s.Put("A@x", SignIn{Token: wcp.Token{Value: "t", Expires: c.t.Add(10 * time.Minute)}})
	if tok, ok := s.Get("a@X"); !ok || tok.Value != "t" {
		t.Fatal("names should not depend on case")
	}
	c.t = c.t.Add(9*time.Minute + 30*time.Second)
	if _, ok := s.Get("a@x"); ok {
		t.Error("a token with less than a minute left was returned")
	}
	s.Put("a@x", SignIn{Token: wcp.Token{Value: "t2", Expires: c.t.Add(time.Hour)}})
	s.Delete("a@x")
	if _, ok := s.Get("a@x"); ok {
		t.Error("token after Delete")
	}
}

func TestTickets(t *testing.T) {
	c := &clock{time.Now()}
	s := New(c.now)
	a, b := s.Ticket("a@x"), s.Ticket("b@x")
	if a == b || len(a) < 40 {
		t.Fatalf("tickets %q %q", a, b)
	}
	if u, ok := s.Redeem(a); !ok || u != "a@x" {
		t.Fatal("redeem")
	}
	if _, ok := s.Redeem(a); ok {
		t.Error("a ticket was redeemed twice")
	}
	c.t = c.t.Add(TicketValid + time.Second)
	if _, ok := s.Redeem(b); ok {
		t.Error("an expired ticket was redeemed")
	}
}

func TestFailedSignIns(t *testing.T) {
	c := &clock{time.Now()}
	s := New(c.now)
	for i := 0; i < FailedLimit; i++ {
		done, ok := s.Attempt("a@x")
		if !ok {
			t.Fatalf("locked after %d failures", i)
		}
		done(true)
	}
	if _, ok := s.Attempt("a@x"); ok {
		t.Error("not locked")
	}
	if _, ok := s.Attempt("b@x"); !ok {
		t.Error("another user is locked")
	}
	c.t = c.t.Add(FailedWindow)
	done, ok := s.Attempt("a@x")
	if !ok {
		t.Fatal("still locked after the window")
	}
	done(false)
	done(true) // only the first call counts
	if _, ok := s.Attempt("a@x"); !ok {
		t.Error("a sign-in that worked counted as a failure")
	}
}

func TestParallelSignIns(t *testing.T) {
	s := New(nil)
	var under []func(bool)
	for i := 0; i < FailedLimit; i++ {
		done, ok := s.Attempt("a@x")
		if !ok {
			t.Fatalf("refused sign-in %d while the others are under way", i)
		}
		under = append(under, done)
	}
	if _, ok := s.Attempt("a@x"); ok {
		t.Fatal("more sign-ins under way than the limit")
	}
	under[0](false)
	if _, ok := s.Attempt("a@x"); !ok {
		t.Error("still refused after a sign-in finished")
	}
}

func TestIdleAndTrack(t *testing.T) {
	c := &clock{time.Now()}
	s := New(c.now)
	s.Put("a@x", SignIn{Token: wcp.Token{Value: "t", Expires: c.t.Add(10 * time.Hour)}})
	s.Touch("nobody@x") // not signed in: no entry, nothing idle
	c.t = c.t.Add(30 * time.Minute)
	if idle := s.Idle(time.Hour); len(idle) != 0 {
		t.Errorf("idle after 30 minutes: %v", idle)
	}
	c.t = c.t.Add(30 * time.Minute)
	if idle := s.Idle(time.Hour); len(idle) != 1 || idle[0] != "a@x" {
		t.Errorf("idle after an hour: %v", idle)
	}
	s.Touch("A@x")
	if idle := s.Idle(time.Hour); len(idle) != 0 {
		t.Errorf("idle right after Touch: %v", idle)
	}
	var ended int
	untrack := s.Track("a@x", func(string) { ended++ })
	s.Track("a@x", func(string) { ended++ })
	untrack()
	for _, end := range s.Delete("a@x") {
		end("bye")
	}
	if ended != 1 {
		t.Errorf("Delete returned %d closers, want the 1 still tracked", ended)
	}
	if idle := s.Idle(0); len(idle) != 0 {
		t.Errorf("a signed-out user is idle: %v", idle)
	}
}
