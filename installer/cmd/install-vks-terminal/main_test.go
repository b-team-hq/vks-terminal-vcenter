// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/console"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/trust"
)

// The tests run with no terminal, wherever they are run from: nothing they do may wait for an
// answer. Their servers are on this machine: a proxy that this machine is set to use is not for them.
func TestMain(m *testing.M) {
	newConsole = func(out io.Writer) *console.Console {
		return console.NewWith(out, func() (console.Terminal, error) { return nil, errors.New("no terminal") })
	}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		os.Unsetenv(name)
	}
	os.Exit(m.Run())
}

// quiet is a console with no terminal, and what it says.
func quiet() (*console.Console, *bytes.Buffer) {
	said := &bytes.Buffer{}
	return newConsole(said), said
}

// testCA is a root CA named Test CA, as PEM text.
func testCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestRun(t *testing.T) {
	t.Setenv("VSPHERE_USER", "")
	for _, c := range []struct {
		args        string
		code        int
		out, errors string
	}{
		{"--help", 0, usage, ""},
		{"--status -h --bogus", 0, usage, ""},
		{"--bogus", 2, "", usage},
		{"status", 2, "", usage},
		{"--version", 0, "install-vks-terminal built from source, of no release\n", ""},
		{"--vcenter", 1, "", "install-vks-terminal: --vcenter needs a value\n"},
		{"--install --remove", 1, "", "install-vks-terminal: one of --install, --register, --status, --remove\n"},
		{"--status --reset-settings", 1, "", "install-vks-terminal: --reset-settings goes with --install\n"},
		{"--status --keep-service", 1, "", "install-vks-terminal: --keep-service goes with --remove\n"},
		{"--status", 1, "", "install-vks-terminal: pass --vcenter HOST, or run this in a terminal\n"},
		{"--status --vcenter vcenter.example.com", 1, "", "install-vks-terminal: pass --user USER, or run this in a terminal\n"},
		{"--vcenter vcenter.example.com --user a --idle-sign-out 601", 1, "",
			"==> Installing VKS Terminal for vCenter (--status, --register and --remove do the rest; --help lists every option)\n" +
				"install-vks-terminal: --idle-sign-out takes minutes, 0 to 600\n"},
	} {
		t.Setenv("VSPHERE_PASSWORD", "made-up")
		var out, errors bytes.Buffer
		code := run(strings.Fields(c.args), &out, &errors)
		if code != c.code || out.String() != c.out || errors.String() != c.errors {
			t.Errorf("%s: exit %d, said %q and %q; want exit %d, %q and %q", c.args, code, out.String(), errors.String(), c.code, c.out, c.errors)
		}
		// Nothing this runs needs the password in its environment.
		if _, set := os.LookupEnv("VSPHERE_PASSWORD"); set {
			t.Errorf("%s: VSPHERE_PASSWORD is still in the environment", c.args)
		}
	}
	var out, said bytes.Buffer
	// The licences are in a build that the Makefile makes; the source has a placeholder for them,
	// which is not one.
	code := run([]string{"--licenses"}, &out, &said)
	built := code == 0 && strings.HasPrefix(out.String(), "==> licenses/") && said.Len() == 0
	source := code == 1 && out.Len() == 0 && strings.HasPrefix(said.String(), "install-vks-terminal: this build has no licences in it")
	if !built && !source || strings.Contains(out.String(), placeholder) {
		t.Errorf("--licenses: exit %d, said %q and %q", code, out.String(), said.String())
	}
	version = "1.2"
	defer func() { version = "" }()
	said.Reset()
	if code := run([]string{"--help"}, &out, &said); code != 1 || said.String() != "install-vks-terminal: unexpected version 1.2\n" {
		t.Errorf("a version that is none: exit %d, said %q", code, said.String())
	}
	version = "1.2.3"
	out.Reset()
	if code := run([]string{"--version"}, &out, &said); code != 0 || out.String() != "install-vks-terminal 1.2.3\n" {
		t.Errorf("--version: exit %d, said %q", code, out.String())
	}
}

func TestParse(t *testing.T) {
	t.Setenv("VSPHERE_USER", "someone@vsphere.local")
	all := "--vcenter vc.example.com --supervisor one --ca ca.pem --files dir/ --registry registry.example.com/vks/ " +
		"--resolve vc.example.com:443:192.0.2.1 --resolve sup.example.com:6443:192.0.2.2 --vcenter-address 192.0.2.3 --privilege Demo.Use " +
		"--toolbox-image a/b@sha256:abc --idle-sign-out 5 --direct-address terminal.example.com:8443 --keep-service --reset-settings --yes --remove --remove"
	for _, c := range []struct {
		args string
		want options
		err  string
	}{
		{"", options{user: "someone@vsphere.local"}, ""},
		{"--user other --status", options{user: "other", mode: "status"}, ""},
		{all, options{
			mode: "remove", vcenter: "vc.example.com", supervisor: "one", user: "someone@vsphere.local", ca: "ca.pem", files: "dir",
			registry: "registry.example.com/vks", resolves: []string{"vc.example.com:443:192.0.2.1", "sup.example.com:6443:192.0.2.2"},
			vcAddress: "192.0.2.3", privilege: "Demo.Use", toolboxImage: "a/b@sha256:abc", idle: "5", directAddress: "terminal.example.com:8443", keepService: true, resetSettings: true, yes: true,
		}, ""},
		// A value is the next argument, whatever it looks like.
		{"--privilege --yes", options{user: "someone@vsphere.local", privilege: "--yes"}, ""},
		{"--user", options{}, "--user needs a value"},
		{"--yes --resolve", options{}, "--resolve needs a value"},
		{"--vcenter -", options{}, "--vcenter needs a value"},
		{"--install --status", options{}, "one of --install, --register, --status, --remove"},
		{"--register --remove", options{}, "one of --install, --register, --status, --remove"},
		{"--yes extra", options{}, errUsage.Error()},
		{"--Yes", options{}, errUsage.Error()},
		{"--yes=true", options{}, errUsage.Error()},
		{"-y", options{}, errUsage.Error()},
		{"--yes --help", options{}, errHelp.Error()},
		{"-h", options{}, errHelp.Error()},
		{"--version", options{}, errVersion.Error()},
		{"--licenses", options{}, errLicenses.Error()},
	} {
		got, err := parse(strings.Fields(c.args))
		if c.err != "" {
			if err == nil || err.Error() != c.err || got != nil {
				t.Errorf("%q: error %v, want %q", c.args, err, c.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(*got, c.want) {
			t.Errorf("%q:\n got %+v, error %v\nwant %+v", c.args, got, err, c.want)
		}
	}
	if _, err := parse([]string{"--vcenter", ""}); err == nil || err.Error() != "--vcenter needs a value" {
		t.Errorf("an empty value: error %v", err)
	}
}

func TestCheck(t *testing.T) {
	folder := t.TempDir()
	ca, notCA := filepath.Join(folder, "ca.pem"), filepath.Join(folder, "not-ca.pem")
	if err := os.WriteFile(notCA, []byte("-----BEGIN CERTIFICATE-----\nbm90IG9uZQ==\n-----END CERTIFICATE-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ca, []byte("A CA\n"+testCA(t)), 0o600); err != nil {
		t.Fatal(err)
	}
	digest := "@sha256:" + strings.Repeat("0123456789abcdef", 4)
	base := func(change func(o *options)) *options {
		o := &options{mode: "status", vcenter: "vcenter.example.com", user: "administrator@vsphere.local"}
		change(o)
		return o
	}
	for _, c := range []struct {
		name   string
		o      *options
		want   string // the error, or none
		wanted func(o *options) bool
	}{
		{"the least", base(func(o *options) {}), "", nil},
		{"no mode", base(func(o *options) { o.mode = "" }), "", func(o *options) bool { return o.mode == "install" }},
		{"an address as a browser has it", base(func(o *options) { o.vcenter = " https://vcenter.example.com:8443/ " }), "",
			func(o *options) bool { return o.vcenter == "vcenter.example.com:8443" }},
		{"an address with a path", base(func(o *options) { o.vcenter = "vcenter.example.com/ui" }), "vCenter's address must be a host name, e.g. vcenter.example.com", nil},
		{"an address with a user", base(func(o *options) { o.vcenter = "a@vcenter.example.com" }), "vCenter's address must be a host name, e.g. vcenter.example.com", nil},
		{"no address", base(func(o *options) { o.vcenter = "" }), "pass --vcenter HOST, or run this in a terminal", nil},
		{"no user", base(func(o *options) { o.user = "" }), "pass --user USER, or run this in a terminal", nil},
		{"a user with a colon", base(func(o *options) { o.user = "a:b" }), "unexpected characters in the user name", nil},
		{"a user with a blank", base(func(o *options) { o.user = "a b" }), "unexpected characters in the user name", nil},
		{"a user with a new line", base(func(o *options) { o.user = "a\nb" }), "unexpected characters in the user name", nil},
		{"--keep-service", base(func(o *options) { o.keepService = true }), "--keep-service goes with --remove", nil},
		{"--keep-service with --remove", base(func(o *options) { o.mode, o.keepService = "remove", true }), "", nil},
		{"--reset-settings", base(func(o *options) { o.mode, o.resetSettings = "remove", true }), "--reset-settings goes with --install", nil},
		{"--reset-settings with --install", base(func(o *options) { o.mode, o.resetSettings = "install", true }), "", nil},
		{"minutes", base(func(o *options) { o.idle = "600" }), "", nil},
		{"no minutes", base(func(o *options) { o.idle = "0" }), "", nil},
		{"too many minutes", base(func(o *options) { o.idle = "601" }), "--idle-sign-out takes minutes, 0 to 600", nil},
		{"minutes below none", base(func(o *options) { o.idle = "-1" }), "--idle-sign-out takes minutes, 0 to 600", nil},
		{"minutes in words", base(func(o *options) { o.idle = "soon" }), "--idle-sign-out takes minutes, 0 to 600", nil},
		{"minutes of four digits", base(func(o *options) { o.idle = "0060" }), "--idle-sign-out takes minutes, 0 to 600", nil},
		{"a direct address", base(func(o *options) { o.directAddress = "terminal.example.com" }), "", nil},
		{"a direct address with a port", base(func(o *options) { o.directAddress = "192.0.2.7:8443" }), "", nil},
		{"a direct address as a browser has it", base(func(o *options) { o.directAddress = "https://terminal.example.com/" }),
			"--direct-address takes a host name or an address, with a port or without, e.g. terminal.example.com", nil},
		{"a direct address with a quote", base(func(o *options) { o.directAddress = `terminal.example.com"` }),
			"--direct-address takes a host name or an address, with a port or without, e.g. terminal.example.com", nil},
		{"a direct address with a blank", base(func(o *options) { o.directAddress = "terminal example.com" }),
			"--direct-address takes a host name or an address, with a port or without, e.g. terminal.example.com", nil},
		{"a pinned image", base(func(o *options) { o.toolboxImage = "registry.example.com/a/b" + digest }), "", nil},
		{"an image by its tag", base(func(o *options) { o.toolboxImage = "registry.example.com/a/b:1.0" }),
			"--toolbox-image registry.example.com/a/b:1.0 has no digest. Users' tokens go into pods of this image, so whoever can move its tag could change them: pin it as IMAGE@sha256:DIGEST.", nil},
		{"an image with a short digest", base(func(o *options) { o.toolboxImage = "a/b@sha256:abc" }),
			"--toolbox-image a/b@sha256:abc has no digest. Users' tokens go into pods of this image, so whoever can move its tag could change them: pin it as IMAGE@sha256:DIGEST.", nil},
		{"--resolve", base(func(o *options) { o.resolves = []string{"vcenter.example.com:443:192.0.2.1"} }), "", nil},
		{"--resolve to a name", base(func(o *options) { o.resolves = []string{"vcenter.example.com:443:other.example.com"} }),
			"--resolve takes HOST:PORT:IP, such as vcenter.example.com:443:192.0.2.10", nil},
		{"a CA", base(func(o *options) { o.ca = ca }), "", func(o *options) bool { return len(o.cas) == 1 && trust.Subject(o.cas[0]) == "CN=Test CA" }},
		{"a CA file that is none", base(func(o *options) { o.ca = notCA }), "--ca " + notCA + " is not a PEM certificate file", nil},
		{"a CA file that is not there", base(func(o *options) { o.ca = ca + ".gone" }), "--ca " + ca + ".gone is not a PEM certificate file", nil},
		{"a registry", base(func(o *options) { o.registry = "registry.example.com:5000/vks/mirror" }), "", nil},
		{"a registry in capitals", base(func(o *options) { o.registry = "Registry.example.com" }), "--registry must look like registry.example.com[:port][/path], in lower case", nil},
		{"a registry as an address", base(func(o *options) { o.registry = "https://registry.example.com" }), "--registry must look like registry.example.com[:port][/path], in lower case", nil},
	} {
		con, _ := quiet()
		err := c.o.check(con, &trust.Dialer{})
		if (err == nil) != (c.want == "") || (err != nil && err.Error() != c.want) {
			t.Errorf("%s: error %v, want %q", c.name, err, c.want)
		}
		if err == nil && c.wanted != nil && !c.wanted(c.o) {
			t.Errorf("%s: %+v", c.name, c.o)
		}
	}
}
