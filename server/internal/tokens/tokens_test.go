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
	s.Put("A@x", wcp.Token{Value: "t", Expires: c.t.Add(10 * time.Minute)})
	if tok, ok := s.Get("a@X"); !ok || tok.Value != "t" {
		t.Fatal("names should not depend on case")
	}
	c.t = c.t.Add(9*time.Minute + 30*time.Second)
	if _, ok := s.Get("a@x"); ok {
		t.Error("a token with less than a minute left was returned")
	}
	s.Put("a@x", wcp.Token{Value: "t2", Expires: c.t.Add(time.Hour)})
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
		if !s.Allowed("a@x") {
			t.Fatalf("locked after %d failures", i)
		}
		s.Failed("a@x")
	}
	if s.Allowed("a@x") {
		t.Error("not locked")
	}
	if !s.Allowed("b@x") {
		t.Error("another user is locked")
	}
	c.t = c.t.Add(FailedWindow)
	if !s.Allowed("a@x") {
		t.Error("still locked after the window")
	}
}
