// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/console"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/vsphere"
)

// reports is an installer whose vCenter answers each read of the service on the Supervisor with the
// next of states, and with the last of them from then on. A state is "STATUS VERSION"; an HTTP
// code, as "503", for a vCenter that answers with that and nothing else; or "[]", for an answer
// that is not the record. reads is how often the service was read, and said is what the run said.
func reports(states ...string) (in *installer, reads *int, said *bytes.Buffer) {
	reads, said = new(int), &bytes.Buffer{}
	wait := func(time.Duration) {}
	in = &installer{con: console.New(said), wait: wait, sup: vsphere.Supervisor{ID: "sup-1", Name: "test"}, serviceVersion: "1.2.0"}
	in.vc = &vsphere.Client{Host: "vc.invalid", Wait: wait, HTTP: answering(func(r *http.Request) (int, string) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/supervisor-services/"+serviceID) {
			return http.StatusTeapot, "not a read of the service"
		}
		state := states[min(*reads, len(states)-1)]
		*reads++
		if code, err := strconv.Atoi(state); err == nil {
			return code, ""
		}
		if state == "[]" {
			return 200, state
		}
		status, version, _ := strings.Cut(state, " ")
		return 200, fmt.Sprintf(`{"config_status": %q, "current_version": %q}`, status, version)
	})}
	return in, reads, said
}

// repeat is state, n times.
func repeat(state string, n int) []string {
	states := make([]string, n)
	for i := range states {
		states[i] = state
	}
	return states
}

// The wait for vCenter to report the service configured ends at CONFIGURED at this version, at an
// ERROR that stays, and at a state that cannot be read: at once if asking again cannot help.
func TestUntilConfigured(t *testing.T) {
	ctx := context.Background()
	const unread = "vCenter does not say how it is there: "
	for name, c := range map[string]struct {
		states []string
		reads  int
		why    string
	}{
		"another version, then this one":   {[]string{"CONFIGURING 1.1.0", "CONFIGURED 1.1.0", "CONFIGURING 1.2.0", "CONFIGURED 1.2.0"}, 4, ""},
		"this version already":             {[]string{"CONFIGURED 1.2.0"}, 1, ""},
		"not found for a moment":           {[]string{"404", "404", "CONFIGURING 1.2.0", "CONFIGURED 1.2.0"}, 4, ""},
		"an ERROR that passes":             {append(repeat("ERROR 1.2.0", errorTries), "CONFIGURED 1.2.0"), errorTries + 1, ""},
		"an ERROR that stays":              {[]string{"CONFIGURING 1.2.0", "ERROR 1.2.0"}, 1 + errorTries + 1, "the Supervisor could not configure the service"},
		"never configured":                 {[]string{"CONFIGURING 1.2.0"}, 90, "the service is not configured after 15 minutes (CONFIGURING 1.2.0)"},
		"never there":                      {[]string{"404"}, 90, "the service is not configured after 15 minutes (not configured)"},
		"refused":                          {[]string{"CONFIGURING 1.2.0", "403"}, 2, unread + "HTTP 403"},
		"signed out":                       {[]string{"401"}, 1, unread + "HTTP 401"},
		"not the record":                   {[]string{"[]"}, 1, unread + "an answer that is not one this installer knows"},
		"busy for a moment":                {append(append(repeat("503", unreadTries-1), "CONFIGURING 1.2.0"), append(repeat("503", unreadTries-1), "CONFIGURED 1.2.0")...), 2 * unreadTries, ""},
		"busy for a minute":                {[]string{"CONFIGURING 1.2.0", "503"}, 1 + unreadTries, unread + "HTTP 503"},
		"an answer of another kind, twice": {[]string{"400", "400", "CONFIGURED 1.2.0"}, 3, ""},
	} {
		in, reads, said := reports(c.states...)
		err := in.untilConfigured(ctx)
		if *reads != c.reads || (err == nil) != (c.why == "") || (err != nil && !strings.Contains(err.Error(), c.why)) {
			t.Errorf("%s: the error %v after %d reads, want %q after %d; it said %q", name, err, *reads, c.why, c.reads, said)
		}
		if err != nil && strings.Contains(c.why, unread) && !strings.Contains(err.Error(), "--status shows it, and running this again finishes it") {
			t.Errorf("%s: the error does not say what to run: %v", name, err)
		}
	}
	// An ERROR is said once, with how long the run waits for it to pass.
	in, _, said := reports(append(repeat("ERROR 1.2.0", 3), "CONFIGURED 1.2.0")...)
	if err := in.waitConfigured(ctx); err != nil || strings.Count(said.String(), "vCenter reports the service in ERROR") != 1 {
		t.Errorf("an ERROR that passes: %v, said %q", err, said)
	}
}

// A wait is limited by its tries, and by the time their pauses add up to: a server that is slow
// to answer does not stretch it.
func TestPoll(t *testing.T) {
	ctx := context.Background()
	in := &installer{wait: func(time.Duration) {}}
	n := 0
	if ok, err := in.poll(ctx, 7, time.Hour, func() (bool, error) { n++; return false, nil }); ok || err != nil || n != 7 {
		t.Errorf("a check that never says yes ran %d times (%t, %v), want 7", n, ok, err)
	}
	n = 0
	if ok, err := in.poll(ctx, 7, time.Hour, func() (bool, error) { n++; return n == 3, nil }); !ok || err != nil || n != 3 {
		t.Errorf("a check that says yes the third time ran %d times (%t, %v)", n, ok, err)
	}
	n = 0
	failed := fmt.Errorf("failed")
	if ok, err := in.poll(ctx, 7, time.Hour, func() (bool, error) { n++; return false, failed }); ok || err != failed || n != 1 {
		t.Errorf("a check that fails ran %d times (%t, %v)", n, ok, err)
	}
	// 1000 tries a millisecond apart are a second: checks that take a fifth of one each do not run 1000 times.
	n = 0
	if ok, err := in.poll(ctx, 1000, time.Millisecond, func() (bool, error) { n++; time.Sleep(200 * time.Millisecond); return false, nil }); ok || err != nil || n > 20 {
		t.Errorf("slow checks ran %d times (%t, %v): the time they took did not count", n, ok, err)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	n = 0
	if ok, err := in.poll(stopped, 7, time.Hour, func() (bool, error) { n++; return false, nil }); ok || err != nil || n != 1 {
		t.Errorf("a run that was stopped checked %d times (%t, %v)", n, ok, err)
	}

	again := &retries{tries: 3, pause: time.Hour}
	for n = 0; again.again(); n++ {
	}
	if n != 3 || again.n != 3 {
		t.Errorf("3 tries were %d", n)
	}
	again = &retries{tries: 1000, pause: time.Millisecond}
	for n = 0; again.again(); n++ {
		time.Sleep(200 * time.Millisecond)
	}
	if n > 20 {
		t.Errorf("slow tries were %d: the time they took did not count", n)
	}
}
