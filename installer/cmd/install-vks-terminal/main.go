// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// install-vks-terminal installs VKS Terminal for vCenter on a Supervisor and registers its vSphere
// Client plugin, as a vCenter administrator; or shows it, registers the plugin again, or removes
// it. It asks before it changes anything, and for whatever it is not given.
//
// It is one program with nothing to install beside it. It talks to vCenter, to the Supervisor, to
// the server it installs, and to GitHub only to download this release's supervisor-service.yaml.
// The password is typed without echo, or read from VSPHERE_PASSWORD, and stays in this process's
// memory: never a command line, never a file. Every TLS connection is verified: vCenter by this
// machine's CAs, --ca, or vCenter's own root CA once you have checked its fingerprint; the
// Supervisor by vCenter's trusted roots; the server by the certificate it published.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/console"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/release"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/trust"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/vsphere"
)

// version is the release this installer is of. The build sets it (the Makefile, from ../VERSION);
// one built without it knows no release, and installs only with --files.
var version string

// noWait is set in no release, and by nothing in the Makefile. A build made with -X main.noWait=1
// takes no time for the waits between tries, for a test that runs the installer whole.
var noWait string

const (
	me              = "install-vks-terminal"
	product         = "VKS Terminal for vCenter"
	serviceID       = "vks-terminal-vcenter.b-team-hq.github.io"
	extensionKey    = "com.github.b-team-hq.vks-terminal-vcenter"
	namespacePrefix = "svc-vks-terminal-vcenter-"
	releases        = "https://github.com/b-team-hq/vks-terminal-vcenter/releases"
)

// newConsole makes the console of a run. The tests have another, with no terminal.
var newConsole = console.New

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the whole run: its exit code.
func run(args []string, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "%s: %v\n", me, err)
		return 1
	}
	if version != "" && !release.Semver.MatchString(version) {
		return fail(fmt.Errorf("unexpected version %s", version))
	}
	// Nothing this runs needs the password in its environment.
	password := os.Getenv("VSPHERE_PASSWORD")
	os.Unsetenv("VSPHERE_PASSWORD")

	o, err := parse(args)
	switch {
	case errors.Is(err, errHelp):
		fmt.Fprint(stdout, usage)
		return 0
	case errors.Is(err, errUsage):
		fmt.Fprint(stderr, usage)
		return 2
	case errors.Is(err, errVersion):
		fmt.Fprintln(stdout, me, versionOr("built from source, of no release"))
		return 0
	case errors.Is(err, errLicenses):
		if err := printLicenses(stdout); err != nil {
			return fail(err)
		}
		return 0
	case err != nil:
		return fail(err)
	}

	con := newConsole(stderr)
	con.Yes = o.yes
	in := &installer{
		o:        o,
		con:      con,
		stdout:   stdout,
		password: password,
		dialer:   &trust.Dialer{UserAgent: me + "/" + versionOr("dev")},
		wait:     time.Sleep,
	}
	if noWait != "" {
		in.wait = func(time.Duration) {}
	}
	in.vc = &vsphere.Client{Wait: in.wait}

	// Whatever ends the run signs its vCenter sessions out: its end, an error, or a signal.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	signOut := func() { once.Do(in.signOut) }
	signals, over := make(chan os.Signal, 1), make(chan struct{})
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer close(over)
	defer signal.Stop(signals)
	go func() {
		var s os.Signal
		select {
		case s = <-signals:
		case <-over:
			return
		}
		signal.Reset() // a second signal ends it at once
		cancel()
		con.Restore()
		signOut()
		in.sayUnfinished(stderr)
		code := 128 + 15
		if n, ok := s.(syscall.Signal); ok && n > 0 && n < 128 {
			code = 128 + int(n)
		}
		os.Exit(code)
	}()

	err = in.run(ctx)
	if ctx.Err() != nil {
		select {} // a signal is ending the run
	}
	signOut()
	if err != nil {
		code := fail(err)
		in.sayUnfinished(stderr)
		return code
	}
	return 0
}

// versionOr is this installer's version, or otherwise if it has none.
func versionOr(otherwise string) string {
	if version != "" {
		return version
	}
	return otherwise
}
