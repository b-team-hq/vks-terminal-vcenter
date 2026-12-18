// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package settings

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/testpki"
)

func valid() map[string]any {
	return map[string]any{
		"namespace":    "svc-vks-terminal-vcenter-abcde",
		"vcenter":      map[string]any{"host": "vc.example.com", "caBundle": string(testpki.CA()) + string(testpki.CA())},
		"supervisor":   map[string]any{"endpoint": "192.0.2.10"},
		"toolboxImage": "ghcr.io/b-team-hq/vks-terminal/vks-terminal:1.36-0.8.1@sha256:" + strings.Repeat("0", 64),
	}
}

func parse(t *testing.T, m map[string]any) (*Settings, error) {
	t.Helper()
	b, _ := json.Marshal(m)
	return Parse(b)
}

func TestParse(t *testing.T) {
	s, err := parse(t, valid())
	if err != nil {
		t.Fatal(err)
	}
	if s.RequiredPrivilege != "Namespaces.Manage" {
		t.Errorf("default privilege %q", s.RequiredPrivilege)
	}
	if s.Roots() == nil {
		t.Error("no roots")
	}
}

func TestParseMissing(t *testing.T) {
	m := valid()
	delete(m, "toolboxImage")
	m["supervisor"] = map[string]any{}
	_, err := parse(t, m)
	if err == nil || err.Error() != "missing supervisor.endpoint, toolboxImage" {
		t.Fatalf("got %v", err)
	}
}

func TestParseToolboxImageByDigest(t *testing.T) {
	for _, image := range []string{
		"ghcr.io/b-team-hq/vks-terminal/vks-terminal:1.36-0.8.1",
		"ghcr.io/b-team-hq/vks-terminal/vks-terminal@sha256:abc",
		"ghcr.io/b-team-hq/vks-terminal/vks-terminal@sha256:" + strings.Repeat("0", 64) + " ",
	} {
		m := valid()
		m["toolboxImage"] = image
		if _, err := parse(t, m); err == nil || !strings.Contains(err.Error(), "not pinned by digest") {
			t.Errorf("%q: got %v", image, err)
		}
	}
}

func TestParseBadCA(t *testing.T) {
	m := valid()
	m["vcenter"] = map[string]any{"host": "vc.example.com", "caBundle": "not a certificate"}
	if _, err := parse(t, m); err == nil || !strings.Contains(err.Error(), "no PEM certificate") {
		t.Fatalf("got %v", err)
	}
}

func TestIdleSignOut(t *testing.T) {
	s, _ := parse(t, valid())
	if s.IdleSignOut() != DefaultIdleSignOut {
		t.Errorf("default %s", s.IdleSignOut())
	}
	m := valid()
	m["idleSignOutMinutes"] = 0
	if s, err := parse(t, m); err != nil || s.IdleSignOut() != 0 {
		t.Errorf("0: %v %v", s, err)
	}
	m["idleSignOutMinutes"] = 15
	if s, err := parse(t, m); err != nil || s.IdleSignOut().Minutes() != 15 {
		t.Errorf("15: %v", err)
	}
	m["idleSignOutMinutes"] = -1
	if _, err := parse(t, m); err == nil {
		t.Error("-1 accepted")
	}
}

// TestDirectAddress: the address users open goes into a link and into an admission policy, so only
// a host name or an address is taken, with a port or without.
func TestDirectAddress(t *testing.T) {
	if s, err := parse(t, valid()); err != nil || s.DirectAddress != "" {
		t.Errorf("unset: %q, %v", s.DirectAddress, err)
	}
	for _, good := range []string{"terminal.example.com", "192.0.2.32", "terminal.example.com:8443", "t"} {
		m := valid()
		m["directAddress"] = good
		if s, err := parse(t, m); err != nil || s.DirectAddress != good {
			t.Errorf("%q: %v", good, err)
		}
	}
	for _, bad := range []string{"https://terminal.example.com", "terminal.example.com/", "a b", `a"b`, "a:b", "-a", "a.", "[::1]", "a:123456"} {
		m := valid()
		m["directAddress"] = bad
		if _, err := parse(t, m); err == nil || !strings.Contains(err.Error(), "directAddress") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
