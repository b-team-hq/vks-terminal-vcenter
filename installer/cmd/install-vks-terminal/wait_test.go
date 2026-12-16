// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/console"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/vsphere"
)

// reports is an installer whose vCenter answers each read of the service on the Supervisor with the
// next of states ("STATUS VERSION"), and with the last of them from then on. reads is how often the
// service was read, and said is what the run said.
func reports(t *testing.T, states ...string) (in *installer, reads func() int, said *bytes.Buffer) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/supervisor-services/"+serviceID) {
			http.Error(w, "not a read of the service", http.StatusTeapot)
			return
		}
		state := strings.Fields(states[min(n, len(states)-1)])
		n++
		fmt.Fprintf(w, `{"config_status": %q, "current_version": %q}`, state[0], state[1])
	}))
	t.Cleanup(server.Close)
	said = &bytes.Buffer{}
	wait := func(time.Duration) {}
	in = &installer{
		con:            console.New(said),
		wait:           wait,
		vc:             &vsphere.Client{Host: server.Listener.Addr().String(), HTTP: server.Client(), Wait: wait},
		sup:            vsphere.Supervisor{ID: "sup-1", Name: "test"},
		serviceVersion: "1.2.0",
	}
	return in, func() int { mu.Lock(); defer mu.Unlock(); return n }, said
}

func TestWaitConfigured(t *testing.T) {
	const begins = "The Supervisor has this version already"
	ctx := context.Background()

	// A first install, or another version: the first report of CONFIGURED at this version ends the wait.
	in, reads, said := reports(t, "CONFIGURING 1.1.0", "CONFIGURED 1.1.0", "CONFIGURING 1.2.0", "CONFIGURED 1.2.0")
	if err := in.waitConfigured(ctx); err != nil || reads() != 4 || strings.Contains(said.String(), begins) {
		t.Errorf("another version: %v after %d reads, said %q", err, reads(), said)
	}

	// The version the Supervisor has already: vCenter goes on reporting CONFIGURED before it begins,
	// and that report is not the end.
	in, reads, said = reports(t, "CONFIGURED 1.2.0", "CONFIGURED 1.2.0", "CONFIGURING 1.2.0", "CONFIGURING 1.2.0", "CONFIGURED 1.2.0")
	in.again = true
	if err := in.waitConfigured(ctx); err != nil || reads() != 5 || strings.Count(said.String(), begins) != 1 {
		t.Errorf("the same version: %v after %d reads, said %q", err, reads(), said)
	}

	// A vCenter that has nothing to do never leaves CONFIGURED: the wait gives it its time to begin,
	// then takes the report.
	in, reads, _ = reports(t, "CONFIGURED 1.2.0")
	in.again = true
	if err := in.waitConfigured(ctx); err != nil || reads() != beginTries+1 {
		t.Errorf("the same version, and nothing to do: %v after %d reads, want %d", err, reads(), beginTries+1)
	}

	// An ERROR that stays ends the wait, in either case.
	in, reads, _ = reports(t, "CONFIGURED 1.2.0", "ERROR 1.2.0")
	in.again = true
	if err := in.waitConfigured(ctx); err == nil || !strings.Contains(err.Error(), "could not configure the service") || reads() != 1+1+errorTries+1 {
		t.Errorf("the same version, in ERROR: %v after %d reads", err, reads())
	}
}
