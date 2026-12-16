// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package console is how VKS Terminal's installers talk. What they say goes to standard error, a
// line at a time. What they ask is answered on the terminal, never on standard input, so that an
// installer run from a pipe or by a script is not answered by what it is fed; without a terminal
// they say what to pass instead.
package console

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
)

// Console says and asks. The zero value is not usable: make one with New.
type Console struct {
	// Yes answers Ask's questions with yes: --yes.
	Yes bool

	out  io.Writer
	open func() (Terminal, error)

	mu      sync.Mutex
	restore func() // gives the terminal its echo back, while a hidden answer is typed
}

// Terminal is where the answers are typed.
type Terminal interface {
	io.Reader
	io.Closer
	// EchoOff stops the terminal showing what is typed, until restore is called.
	EchoOff() (restore func(), err error)
}

// New is a console that says things on out (standard error) and asks on this process's terminal.
func New(out io.Writer) *Console {
	return &Console{out: out, open: openTerminal}
}

// NewWith is a console that asks on the terminal open gives: for tests.
func NewWith(out io.Writer, open func() (Terminal, error)) *Console {
	return &Console{out: out, open: open}
}

// Info says what the installer is doing.
func (c *Console) Info(format string, a ...any) {
	fmt.Fprintf(c.out, "==> "+format+"\n", a...)
}

// Note says a detail of it.
func (c *Console) Note(format string, a ...any) {
	fmt.Fprintf(c.out, "    "+format+"\n", a...)
}

// Say says lines as they are.
func (c *Console) Say(lines ...string) {
	for _, line := range lines {
		fmt.Fprintln(c.out, line)
	}
}

// HasTerminal is whether there is a terminal to ask on.
func (c *Console) HasTerminal() bool {
	t, err := c.open()
	if err != nil {
		return false
	}
	t.Close()
	return true
}

// AskFor is the answer typed to prompt. instead says what a run without a terminal needs instead.
func (c *Console) AskFor(prompt, instead string) (string, error) {
	return c.askFor(prompt, instead, false)
}

// AskHidden is AskFor for a secret: the terminal does not show what is typed.
func (c *Console) AskHidden(prompt, instead string) (string, error) {
	return c.askFor(prompt, instead, true)
}

func (c *Console) askFor(prompt, instead string, hidden bool) (string, error) {
	t, err := c.open()
	if err != nil {
		return "", fmt.Errorf("%s, or run this in a terminal", instead)
	}
	defer t.Close()
	if !hidden {
		fmt.Fprintf(c.out, "%s: ", prompt)
		return readLine(t), nil
	}
	// A secret is never read from a terminal that would show it, and the terminal stops showing
	// before the question does: what is typed, or pasted, the moment it appears is hidden too.
	restore, err := t.EchoOff()
	if err != nil {
		return "", fmt.Errorf("%s: this terminal cannot hide what is typed", instead)
	}
	c.mu.Lock()
	c.restore = restore
	c.mu.Unlock()
	fmt.Fprintf(c.out, "%s: ", prompt)
	answer := readLine(t)
	c.Restore()
	fmt.Fprintln(c.out)
	return answer, nil
}

// Restore gives the terminal its echo back, if a hidden answer was being typed: for a run that a
// signal ends.
func (c *Console) Restore() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.restore != nil {
		c.restore()
		c.restore = nil
	}
}

// Confirm is whether the answer typed to question is yes. Anything else is no.
func (c *Console) Confirm(question string) (bool, error) {
	t, err := c.open()
	if err != nil {
		return false, fmt.Errorf("%s Answer in a terminal.", question)
	}
	defer t.Close()
	return c.confirm(t, question), nil
}

func (c *Console) confirm(t Terminal, question string) bool {
	fmt.Fprintf(c.out, "%s [y/N] ", question)
	switch strings.ToLower(readLine(t)) {
	case "y", "yes":
		return true
	}
	return false
}

// Ask is Confirm, unless --yes answered already.
func (c *Console) Ask(question string) (bool, error) {
	if c.Yes {
		return true, nil
	}
	t, err := c.open()
	if err != nil {
		return false, fmt.Errorf("%s Answer in a terminal, or pass --yes.", question)
	}
	defer t.Close()
	return c.confirm(t, question), nil
}

// readLine is the line typed, without its end. A terminal that closes gives what was typed so far.
func readLine(r io.Reader) string {
	// A byte at a time: what is typed after the line stays with the terminal.
	var line []byte
	var b [1]byte
	for {
		n, err := r.Read(b[:])
		if n == 1 {
			if b[0] == '\n' {
				break
			}
			line = append(line, b[0])
		}
		if err != nil {
			break
		}
	}
	return strings.TrimSuffix(string(line), "\r")
}

// errNoTerminal is what openTerminal gives where there is none.
var errNoTerminal = errors.New("no terminal")

// file is a terminal that is an open file.
type file struct{ *os.File }
