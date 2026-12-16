// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package console

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// typed is a terminal on which text is typed.
type typed struct {
	*strings.Reader
	out *bytes.Buffer // what the console said

	cannotHide bool
	shown      string // what the console had said when the echo went off
	off, on    int    // how often the echo went off, and came back
	closed     int
}

func (t *typed) Close() error { t.closed++; return nil }

func (t *typed) EchoOff() (func(), error) {
	if t.cannotHide {
		return nil, errors.New("not a terminal that can")
	}
	t.off++
	t.shown = t.out.String()
	return func() { t.on++ }, nil
}

// on is a console whose terminal has text typed on it, and what the console says.
func on(text string) (*Console, *typed, *bytes.Buffer) {
	out := &bytes.Buffer{}
	terminal := &typed{Reader: strings.NewReader(text), out: out}
	return NewWith(out, func() (Terminal, error) { return terminal, nil }), terminal, out
}

// none is a console with no terminal.
func none() (*Console, *bytes.Buffer) {
	out := &bytes.Buffer{}
	return NewWith(out, func() (Terminal, error) { return nil, errNoTerminal }), out
}

func TestSays(t *testing.T) {
	c, out := none()
	c.Info("Signing in to %s", "vCenter")
	c.Note("%d left", 2)
	c.Say("one", "two")
	if got, want := out.String(), "==> Signing in to vCenter\n    2 left\none\ntwo\n"; got != want {
		t.Errorf("said %q, want %q", got, want)
	}
}

func TestAskFor(t *testing.T) {
	c, terminal, out := on("vcenter.example.com\r\nthe next answer\n")
	answer, err := c.AskFor("vCenter's address", "pass --vcenter HOST")
	if answer != "vcenter.example.com" || err != nil {
		t.Errorf("answer %q, error %v", answer, err)
	}
	if got := out.String(); got != "vCenter's address: " {
		t.Errorf("asked %q", got)
	}
	// What is typed after the line is the next question's.
	if rest := terminal.Len(); rest != len("the next answer\n") {
		t.Errorf("%d bytes are left on the terminal, want the next line", rest)
	}
	if terminal.closed != 1 || terminal.off != 0 {
		t.Errorf("closed %d times, echo off %d times", terminal.closed, terminal.off)
	}
}

func TestAskForWithoutATerminal(t *testing.T) {
	c, out := none()
	_, err := c.AskFor("vCenter's address", "pass --vcenter HOST")
	if err == nil || err.Error() != "pass --vcenter HOST, or run this in a terminal" {
		t.Errorf("error %v", err)
	}
	if out.Len() != 0 {
		t.Errorf("asked %q with no terminal to answer on", out)
	}
}

func TestAskHidden(t *testing.T) {
	c, terminal, out := on("made-up\n")
	answer, err := c.AskHidden("Password", "set VSPHERE_PASSWORD")
	if answer != "made-up" || err != nil {
		t.Errorf("answer %q, error %v", answer, err)
	}
	if terminal.shown != "" {
		t.Errorf("the question %q showed before the echo went off", terminal.shown)
	}
	if terminal.off != 1 || terminal.on != 1 {
		t.Errorf("echo off %d times, back %d times", terminal.off, terminal.on)
	}
	// The new line that ends the answer was not shown: the console adds it.
	if got := out.String(); got != "Password: \n" {
		t.Errorf("said %q", got)
	}
	c.Restore()
	if terminal.on != 1 {
		t.Errorf("the echo came back %d times", terminal.on)
	}
}

func TestAskHiddenNeedsATerminalThatHides(t *testing.T) {
	c, terminal, out := on("made-up\n")
	terminal.cannotHide = true
	answer, err := c.AskHidden("Password", "set VSPHERE_PASSWORD")
	if answer != "" || err == nil || !strings.HasPrefix(err.Error(), "set VSPHERE_PASSWORD: ") {
		t.Errorf("answer %q, error %v", answer, err)
	}
	if out.Len() != 0 || terminal.Len() != len("made-up\n") {
		t.Errorf("asked %q, and read from a terminal that shows what is typed", out)
	}
}

func TestConfirm(t *testing.T) {
	for typed, want := range map[string]bool{
		"y\n": true, "Y\n": true, "yes\n": true, "YES\r\n": true,
		"\n": false, "n\n": false, "yes please\n": false, " y\n": false, "yy\n": false, "": false, "y": true,
	} {
		c, _, out := on(typed)
		got, err := c.Confirm("Trust this CA?")
		if got != want || err != nil {
			t.Errorf("%q: %v, error %v, want %v", typed, got, err, want)
		}
		if out.String() != "Trust this CA? [y/N] " {
			t.Errorf("asked %q", out)
		}
	}
	c, _ := none()
	if yes, err := c.Confirm("Trust this CA?"); yes || err == nil || err.Error() != "Trust this CA? Answer in a terminal." {
		t.Errorf("without a terminal: %v, error %v", yes, err)
	}
}

func TestAsk(t *testing.T) {
	c, _, _ := on("n\n")
	if yes, _ := c.Ask("Remove?"); yes {
		t.Error("no was taken for yes")
	}
	c, terminal, out := on("n\n")
	c.Yes = true
	if yes, err := c.Ask("Remove?"); !yes || err != nil || out.Len() != 0 || terminal.Len() != 2 {
		t.Errorf("--yes: %v, error %v, asked %q", yes, err, out)
	}
	c, _ = none()
	if yes, err := c.Ask("Remove?"); yes || err == nil || err.Error() != "Remove? Answer in a terminal, or pass --yes." {
		t.Errorf("without a terminal: %v, error %v", yes, err)
	}
	// Confirm is not answered by --yes.
	c, _ = none()
	c.Yes = true
	if yes, err := c.Confirm("Trust this CA?"); yes || err == nil {
		t.Errorf("--yes answered Confirm: %v, error %v", yes, err)
	}
	if !func() bool { c, _, _ := on(""); return c.HasTerminal() }() || c.HasTerminal() {
		t.Error("HasTerminal is wrong")
	}
}
