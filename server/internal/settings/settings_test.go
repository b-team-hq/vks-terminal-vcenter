// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package settings

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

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

// anotherCA is a CA that vCenter does not list, and its certificate as PEM.
func anotherCA(t *testing.T) (*x509.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Another CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// TestSupervisorByName: a Supervisor whose API endpoint has a name, and a certificate for it from
// a CA that vCenter does not list, is reached at the name and verified by that CA too. That CA
// verifies the Supervisor only: not vCenter.
func TestSupervisorByName(t *testing.T) {
	ca, text := anotherCA(t)
	verifies := func(roots *x509.CertPool) bool {
		_, err := ca.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}})
		return err == nil
	}
	s, err := parse(t, valid())
	if err != nil || s.SupervisorAt() != "192.0.2.10" || verifies(s.SupervisorRoots()) || verifies(s.Roots()) {
		t.Fatalf("unset: at %q, %v", s.SupervisorAt(), err)
	}
	if s.Roots().Equal(x509.NewCertPool()) || !s.Roots().Equal(s.SupervisorRoots()) {
		t.Error("unset: the Supervisor is not verified by vCenter's roots alone")
	}
	m := valid()
	m["supervisorAddress"], m["supervisorCA"] = "supervisor.example.com", text
	if s, err = parse(t, m); err != nil || s.SupervisorAt() != "supervisor.example.com" || !verifies(s.SupervisorRoots()) {
		t.Fatalf("set: at %q, %v", s.SupervisorAt(), err)
	}
	if verifies(s.Roots()) {
		t.Error("the Supervisor's CA verifies vCenter too")
	}
	for _, bad := range []string{"https://supervisor.example.com/", "supervisor.example.com/wcp", "a b"} {
		m["supervisorAddress"] = bad
		if _, err := parse(t, m); err == nil || !strings.Contains(err.Error(), "supervisorAddress") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	m["supervisorAddress"], m["supervisorCA"] = "supervisor.example.com", "not a certificate"
	if _, err := parse(t, m); err == nil || !strings.Contains(err.Error(), "supervisorCA holds no PEM certificate") {
		t.Errorf("a CA that is none: %v", err)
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
