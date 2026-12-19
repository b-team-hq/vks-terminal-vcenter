// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/trust"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/vsphere"
)

// issued is a certificate, its key, and the certificate as PEM text.
type issued struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  string
}

// issue makes a certificate named name, signed by parent, or by itself if parent is nil. A CA
// names nothing; any other names name, as a DNS name. It is valid from an hour ago for life.
func issue(t *testing.T, name string, ca bool, parent *issued, life time.Duration) issued {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(life),
		IsCA: ca, BasicConstraintsValid: true,
	}
	if ca {
		template.KeyUsage = x509.KeyUsageCertSign
	} else {
		template.DNSNames = []string{name}
	}
	signer, signerKey := template, key
	if parent != nil {
		signer, signerKey = parent.cert, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, template, signer, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return issued{cert, key, trust.PEM(cert)}
}

// A Supervisor whose API endpoint has a name, and a certificate for that name alone from a CA
// that vCenter does not list: the installer signs in at the name, verified by that CA, and not
// at the address vCenter has, nor by vCenter's roots alone.
func TestSupervisorLoginByName(t *testing.T) {
	vcenterCA := issue(t, "vCenter CA", true, nil, time.Hour)
	publicCA := issue(t, "Public CA", true, nil, time.Hour)
	leaf := issue(t, "supervisor.example.com", false, &publicCA, time.Hour)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path == "POST /wcp/login" {
			fmt.Fprint(w, `{"session_id": "a-token"}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	s.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leaf.cert.Raw}, PrivateKey: leaf.key}}}
	s.Config.ErrorLog = log.New(io.Discard, "", 0) // the refused handshakes below
	s.StartTLS()
	defer s.Close()
	address := strings.TrimPrefix(s.URL, "https://") // 127.0.0.1:PORT
	_, port, _ := strings.Cut(address, ":")
	name := "supervisor.example.com:" + port
	login := func(o *options) error {
		con, _ := quiet()
		o.user = "administrator@vsphere.local"
		dialer := &trust.Dialer{}
		if err := dialer.Resolve(name + ":127.0.0.1"); err != nil {
			t.Fatal(err)
		}
		in := &installer{o: o, con: con, dialer: dialer, trusted: vcenterCA.pem, password: "a-password",
			sup: vsphere.Supervisor{ID: "s1", Name: "East", Endpoint: address}}
		return in.supervisorLogin(context.Background())
	}
	if err := login(&options{supervisorAddress: name, supervisorCAs: publicCA.pem}); err != nil {
		t.Errorf("at the name, with its CA: %v", err)
	}
	// vCenter's roots alone do not verify it, at the name or at the address; and its CA does not
	// verify it at the address, which its certificate does not name.
	err := login(&options{supervisorAddress: name})
	says(t, err, "could not reach the Supervisor at "+name)
	if err != nil && strings.Contains(err.Error(), "--supervisor-address") {
		t.Errorf("at the name, without its CA: the hint names an option that was given: %v", err)
	}
	err = login(&options{})
	says(t, err, "could not reach the Supervisor at "+address)
	says(t, err, "pass --supervisor-address NAME, and --supervisor-ca FILE for the CA")
	says(t, login(&options{supervisorCAs: publicCA.pem}), "could not reach the Supervisor at "+address)
}

// What an install, an upgrade, --register, --status and --remove reach the Supervisor at: this run's options,
// and for each one it does not give, what the installed service has.
func TestReach(t *testing.T) {
	ca := issue(t, "Public CA", true, nil, time.Hour)
	other := issue(t, "Another CA", true, nil, time.Hour)
	reach := func(o *options, settings string) (*installer, string, error) {
		con, said := quiet()
		in := &installer{o: o, con: con, sup: vsphere.Supervisor{ID: "s1", Name: "East", Endpoint: "192.0.2.1"}, trusted: ca.pem}
		in.vc = &vsphere.Client{Host: "vc.invalid", Wait: func(time.Duration) {}, HTTP: answering(func(r *http.Request) (int, string) {
			if settings == "" {
				return 404, `{"error_type":"NOT_FOUND","messages":[]}`
			}
			record, _ := json.Marshal(map[string]string{"yaml_service_config": base64.StdEncoding.EncodeToString([]byte(settings))})
			return 200, string(record)
		})}
		err := in.reach(context.Background())
		return in, said.String(), err
	}
	named, _ := json.Marshal(map[string]any{"requiredPrivilege": "Demo.Use", "supervisorAddress": "supervisor.example.com", "supervisorCA": ca.pem})
	plain := `{"requiredPrivilege":"Demo.Use"}`

	// Not installed, and no options: where vCenter has it, verified by vCenter's roots.
	in, said, err := reach(&options{mode: "install"}, "")
	if err != nil || in.supervisorAt() != "192.0.2.1" || len(in.supervisorRoots()) != 1 || said != "" {
		t.Errorf("not installed: at %q by %d CAs, %v, said %q", in.supervisorAt(), len(in.supervisorRoots()), err, said)
	}
	// An upgrade, --status and --remove find it where the install did.
	for _, mode := range []string{"install", "register", "status", "remove"} {
		in, said, err = reach(&options{mode: mode}, string(named))
		if err != nil || in.supervisorAt() != "supervisor.example.com" || len(in.supervisorRoots()) != 2 ||
			!strings.Contains(said, "keeping --supervisor-address supervisor.example.com") || !strings.Contains(said, "keeping the CAs of --supervisor-ca") {
			t.Errorf("%s keeps: at %q by %d CAs, %v, said %q", mode, in.supervisorAt(), len(in.supervisorRoots()), err, said)
		}
	}
	// What is kept goes back to vCenter as it came.
	text, err := in.serviceValues()
	var sent map[string]any
	if json.Unmarshal(text, &sent); err != nil || sent["supervisorAddress"] != "supervisor.example.com" || sent["supervisorCA"] != strings.TrimRight(ca.pem, "\n") {
		t.Errorf("sent: %v, %v", sent, err)
	}
	// vCenter keeps the settings as YAML of its own writing, the CA in a literal block.
	kept := "requiredPrivilege: Demo.Use\nsupervisorAddress: supervisor.example.com\nsupervisorCA: |-\n  " +
		strings.ReplaceAll(strings.TrimRight(ca.pem, "\n"), "\n", "\n  ") + "\ntoolboxImage: a/b@sha256:abc\n"
	for _, mode := range []string{"install", "register", "status", "remove"} {
		in, _, err = reach(&options{mode: mode}, kept)
		if err != nil || in.supervisorAt() != "supervisor.example.com" || len(in.supervisorRoots()) != 2 || in.o.supervisorCAs != ca.pem {
			t.Errorf("%s keeps what vCenter has as YAML: at %q by %d CAs, %v", mode, in.supervisorAt(), len(in.supervisorRoots()), err)
		}
	}
	// An option replaces what was kept, each by itself.
	in, _, err = reach(&options{mode: "install", supervisorAddress: "other.example.com"}, string(named))
	if err != nil || in.supervisorAt() != "other.example.com" || len(in.supervisorRoots()) != 2 {
		t.Errorf("another name: at %q by %d CAs, %v", in.supervisorAt(), len(in.supervisorRoots()), err)
	}
	in, _, err = reach(&options{mode: "install", supervisorCAs: other.pem + other.pem}, string(named))
	if err != nil || in.supervisorAt() != "supervisor.example.com" || len(in.supervisorRoots()) != 3 {
		t.Errorf("another CA: at %q by %d CAs, %v", in.supervisorAt(), len(in.supervisorRoots()), err)
	}
	// --reset-settings: this run's options alone.
	in, said, err = reach(&options{mode: "install", resetSettings: true}, string(named))
	if err != nil || in.supervisorAt() != "192.0.2.1" || len(in.supervisorRoots()) != 1 || said != "" {
		t.Errorf("--reset-settings: at %q by %d CAs, %v, said %q", in.supervisorAt(), len(in.supervisorRoots()), err, said)
	}
	// An install that set neither has neither, and sends neither.
	in, said, err = reach(&options{mode: "install"}, plain)
	if err != nil || in.supervisorAt() != "192.0.2.1" || len(in.supervisorRoots()) != 1 || said != "" {
		t.Errorf("an install without them: at %q, %v, said %q", in.supervisorAt(), err, said)
	}
	if text, _ = in.serviceValues(); strings.Contains(string(text), "supervisorAddress") || strings.Contains(string(text), "supervisorCA") {
		t.Errorf("sent without them: %s", text)
	}
	// Settings that cannot be read: an upgrade stops with nothing changed, and the other modes
	// go on with what vCenter has.
	for _, bad := range []string{`{"supervisorAddress":"https://supervisor.example.com/"}`, `{"supervisorAddress":["a"]}`, `{"supervisorCA":"not a certificate"}`, "supervisorAddress: [a, b]\n"} {
		_, _, err = reach(&options{mode: "install"}, bad)
		says(t, err, "in the settings vCenter keeps for the installed service")
		says(t, err, "Nothing changed.")
		if in, _, err = reach(&options{mode: "status"}, bad); err != nil || in.supervisorAt() != "192.0.2.1" {
			t.Errorf("--status with %s: at %q, %v", bad, in.supervisorAt(), err)
		}
	}
}

// --supervisor-address takes a host name, and --supervisor-ca a file of PEM certificates.
func TestSupervisorOptions(t *testing.T) {
	folder := t.TempDir()
	caFile, notCA := filepath.Join(folder, "ca.pem"), filepath.Join(folder, "none.pem")
	ca := issue(t, "Public CA", true, nil, time.Hour)
	if err := os.WriteFile(caFile, []byte("a comment\n"+ca.pem), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(notCA, []byte("not a certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check := func(o *options) error {
		con, _ := quiet()
		o.vcenter, o.user = "vc.example.com", "administrator@vsphere.local"
		return o.check(con, &trust.Dialer{})
	}
	o := &options{mode: "status", supervisorAddress: "supervisor.example.com", supervisorCA: caFile}
	if err := check(o); err != nil || o.supervisorCAs != ca.pem {
		t.Errorf("a name and a CA: %v, kept %q", err, o.supervisorCAs)
	}
	says(t, check(&options{mode: "install", supervisorAddress: "https://supervisor.example.com/"}), "--supervisor-address takes the host name")
	says(t, check(&options{mode: "install", supervisorCA: notCA}), "is not a PEM certificate file")
	says(t, check(&options{mode: "install", supervisorCA: filepath.Join(folder, "missing")}), "is not a PEM certificate file")
}
