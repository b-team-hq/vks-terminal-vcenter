// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"testing"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/doc"
)

func TestOlder(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"1.2.3", "1.2.4", true}, {"1.2.4", "1.2.3", false}, {"1.2.3", "1.2.3", false},
		{"1.9.0", "1.10.0", true}, {"0.12.0", "99.0.0", true}, {"1.2", "1.2.0", true},
		// A pre-release comes before its release, and after the release before.
		{"1.2.3-rc.1", "1.2.3", true}, {"1.2.3", "1.2.3-rc.1", false}, {"1.2.2", "1.2.3-rc.1", true}, {"0.12.0", "99.0.0-rc.1", true},
		// Pre-releases: numbers by their value and before words, words by their letters, fewer parts first.
		{"1.0.0-rc.2", "1.0.0-rc.10", true}, {"1.0.0-rc.10", "1.0.0-rc.2", false}, {"1.0.0-alpha", "1.0.0-beta", true},
		{"1.0.0-1", "1.0.0-alpha", true}, {"1.0.0-alpha", "1.0.0-1", false}, {"1.0.0-rc", "1.0.0-rc.1", true}, {"1.0.0-rc10", "1.0.0-rc2", true},
		{"1.0.0-x-y.1", "1.0.0-x-y.2", true},
		// Build metadata does not count.
		{"1.2.3+build.1", "1.2.3+build.2", false}, {"1.2.3+build.9", "1.2.4", true}, {"1.2.3-rc.1+b", "1.2.3", true},
		// What vCenter gives for a service with no version.
		{"0.12.0", "-", false}, {"-", "0.12.0", true},
	} {
		if got := older(c.a, c.b); got != c.want {
			t.Errorf("older(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestUnfinished(t *testing.T) {
	said := func(in *installer) string {
		var to bytes.Buffer
		in.sayUnfinished(&to)
		return to.String()
	}
	// A run that has changed nothing leaves nothing, whatever an install would leave.
	in := &installer{pending: "the install is not finished"}
	if got := said(in); got != "" {
		t.Errorf("before the first change: %q", got)
	}
	// From an install's first change on, it leaves the install unfinished; each later change too.
	in.changing()
	in.changing()
	if got, want := said(in), "install-vks-terminal: the install is not finished: run this again\n"; got != want {
		t.Errorf("after the first change: %q, want %q", got, want)
	}
	in.leaves("%s %d is installed, and its plugin is not registered", "X", 2)
	in.changing() // nothing more is pending
	if got, want := said(in), "install-vks-terminal: X 2 is installed, and its plugin is not registered: run this again\n"; got != want {
		t.Errorf("once installed: %q, want %q", got, want)
	}
	in.leaves("")
	if got := said(in); got != "" {
		t.Errorf("once the run says what is there itself: %q", got)
	}
}

func TestShown(t *testing.T) {
	var out bytes.Buffer
	var to report = shown{&out}
	to.Info("Service: %s, version %s", "CONFIGURED", "1.2.3")
	to.Note("%d other objects", 3)
	if got, want := out.String(), "==> Service: CONFIGURED, version 1.2.3\n    3 other objects\n"; got != want {
		t.Errorf("shown: %q, want %q", got, want)
	}
}

func TestServiceMessages(t *testing.T) {
	for answer, want := range map[string]string{
		`{"config_status":"CONFIGURED"}`:               "",
		`{"config_status":"CONFIGURED","messages":[]}`: "",
		// As vCenter gives them.
		`{"messages":[{"severity":"ERROR","details":{"id":"a.b","default_message":"The package could not be reconciled.","args":[]}}]}`:      "The package could not be reconciled.",
		`{"messages":[{"severity":"WARNING","details":{"default_message":"one"}},{"severity":"ERROR","details":{"default_message":"two"}}]}`: "one; two",
		// Without the severity around them, and in a shape this does not know: nothing is lost.
		`{"messages":[{"default_message":"plain"}]}`:  "plain",
		`{"messages":[{"severity":"ERROR"},"words"]}`: `[{"severity":"ERROR"},"words"]`,
	} {
		value, ok := doc.Parse([]byte(answer))
		if got := serviceMessages(value); !ok || got != want {
			t.Errorf("serviceMessages of %s = %q, want %q", answer, got, want)
		}
	}
}
