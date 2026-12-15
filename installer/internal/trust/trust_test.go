// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package trust

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The tests' servers are on this machine: a proxy that this machine is set to use is not for them.
func TestMain(m *testing.M) {
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		os.Unsetenv(name)
	}
	os.Exit(m.Run())
}

// made is a certificate made for a test, and its key.
type made struct {
	*x509.Certificate
	key *ecdsa.PrivateKey
}

var serial atomic.Int64

// ca makes a CA: a root, or one that parent signs.
func ca(t *testing.T, name string, parent *made) *made {
	return certificate(t, parent, func(c *x509.Certificate) {
		c.Subject = pkix.Name{CommonName: name}
		c.IsCA, c.KeyUsage = true, x509.KeyUsageCertSign
	})
}

// server makes a server's certificate, which parent signs.
func server(t *testing.T, parent *made, change func(*x509.Certificate)) *made {
	return certificate(t, parent, func(c *x509.Certificate) {
		c.Subject = pkix.Name{CommonName: "a server"}
		c.DNSNames, c.IPAddresses = []string{"vcenter.test"}, []net.IP{net.ParseIP("127.0.0.1")}
		c.KeyUsage, c.ExtKeyUsage = x509.KeyUsageDigitalSignature, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		if change != nil {
			change(c)
		}
	})
}

func certificate(t *testing.T, parent *made, fill func(*x509.Certificate)) *made {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(serial.Add(1)),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		BasicConstraintsValid: true,
	}
	fill(template)
	signer, signerKey := template, key
	if parent != nil {
		signer, signerKey = parent.Certificate, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, template, signer, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &made{c, key}
}

// site is a server that sends chain, its own certificate first, and counts what it is asked.
type site struct {
	*httptest.Server
	asked atomic.Int64
	agent atomic.Value
}

func serve(t *testing.T, chain ...*made) *site {
	s := &site{}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.asked.Add(1)
		s.agent.Store(r.UserAgent())
		if r.URL.Path == "/elsewhere" {
			http.Redirect(w, r, "/", http.StatusFound)
		}
	}))
	sent := tls.Certificate{PrivateKey: chain[0].key}
	for _, c := range chain {
		sent.Certificate = append(sent.Certificate, c.Raw)
	}
	s.TLS = &tls.Config{Certificates: []tls.Certificate{sent}}
	s.Config.ErrorLog = log.New(io.Discard, "", 0) // the handshakes that clients end
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func (s *site) port() string {
	_, port, _ := net.SplitHostPort(s.Listener.Addr().String())
	return port
}

// get is the HTTP code that address answers client with, or 0 and why it did not.
func get(client *http.Client, address string) (int, error) {
	answer, err := client.Get(address)
	if err != nil {
		return 0, err
	}
	answer.Body.Close()
	return answer.StatusCode, nil
}

func TestResolve(t *testing.T) {
	for option, want := range map[string]string{
		"vcenter.example.com:443:192.0.2.10":    "vcenter.example.com:443 192.0.2.10:443",
		"VCenter.Example.com:8443:192.0.2.1":    "vcenter.example.com:8443 192.0.2.1:8443",
		"vcenter.example.com:443:[2001:db8::1]": "vcenter.example.com:443 [2001:db8::1]:443",
		"vcenter.example.com:443:2001:db8::1":   "vcenter.example.com:443 [2001:db8::1]:443",
		"vcenter.example.com:443":               "",
		"vcenter.example.com:443:":              "",
		"vcenter.example.com:443:other.example": "",
		"vcenter.example.com:https:192.0.2.10":  "",
		"vcenter.example.com:0:192.0.2.10":      "",
		"vcenter.example.com:65536:192.0.2.10":  "",
		":443:192.0.2.10":                       "",
		"192.0.2.10":                            "",
		"":                                      "",
	} {
		d := &Dialer{}
		err := d.Resolve(option)
		got := ""
		for from, to := range d.to {
			got = from + " " + to
		}
		if got != want || (err == nil) != (want != "") {
			t.Errorf("Resolve(%q): %q, error %v; want %q", option, got, err, want)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "--resolve takes HOST:PORT:IP") {
			t.Errorf("Resolve(%q): error %v", option, err)
		}
	}
}

func TestClient(t *testing.T) {
	root, other := ca(t, "Test CA", nil), ca(t, "Another CA", nil)
	between := ca(t, "Test CA 2", root)
	own := server(t, between, nil)
	s := serve(t, own, between)
	d := &Dialer{UserAgent: "install-vks-terminal/test"}
	for _, option := range []string{"vcenter.test:" + s.port() + ":127.0.0.1", "another.test:" + s.port() + ":127.0.0.1"} {
		if err := d.Resolve(option); err != nil {
			t.Fatal(err)
		}
	}
	here, named, misnamed := "https://127.0.0.1:"+s.port()+"/", "https://vcenter.test:"+s.port()+"/", "https://another.test:"+s.port()+"/"
	roots, others := []*x509.Certificate{root.Certificate}, []*x509.Certificate{other.Certificate}
	for _, c := range []struct {
		name    string
		config  *tls.Config
		address string
		want    int // the HTTP code, or 0 for a server that is not verified
	}{
		{"its CA", Only(roots), here, 200},
		{"its CA, by the name --resolve gives an address", Only(roots), named, 200},
		{"its CA, by a name its certificate does not have", Only(roots), misnamed, 0},
		{"another CA", Only(others), here, 0},
		{"no CA", Only(nil), here, 0},
		{"this machine's CAs", System(), here, 0},
		{"its key", Pinned(own.Certificate), here, 200},
		{"its key, whatever its name", Pinned(own.Certificate), misnamed, 200},
		{"another key", Pinned(server(t, between, nil).Certificate), here, 0},
		{"its CA's key", Pinned(between.Certificate), here, 0},
		{"a redirect, which is not followed", Only(roots), here + "elsewhere", 302},
	} {
		before := s.asked.Load()
		code, err := get(d.Client(c.config, time.Minute), c.address)
		if code != c.want {
			t.Errorf("%s: HTTP %d, error %v; want HTTP %d", c.name, code, err, c.want)
		}
		if asked := s.asked.Load() - before; (c.want == 0) != (asked == 0) || asked > 1 {
			t.Errorf("%s: the server was asked %d times", c.name, asked)
		}
	}
	if agent := s.agent.Load(); agent != "install-vks-terminal/test" {
		t.Errorf("the client named itself %q", agent)
	}
	plain := httptest.NewServer(http.NotFoundHandler())
	defer plain.Close()
	if code, err := get(d.Client(Only(roots), time.Minute), plain.URL); err == nil || !strings.Contains(err.Error(), "is not an https address") {
		t.Errorf("http: HTTP %d, error %v", code, err)
	}
}

func TestSent(t *testing.T) {
	root := ca(t, "Test CA", nil)
	between := ca(t, "Test CA 2", root)
	own := server(t, between, nil)
	s := serve(t, own, between)
	d := &Dialer{}
	sent, err := d.Sent(context.Background(), s.URL, time.Minute)
	if err != nil || len(sent) != 2 || !sent[0].Equal(own.Certificate) || !sent[1].Equal(between.Certificate) {
		t.Errorf("%d certificates, error %v", len(sent), err)
	}
	// It reads the certificates of a server nothing verifies, and so asks it nothing.
	if asked := s.asked.Load(); asked != 0 {
		t.Errorf("the server was asked %d times", asked)
	}
	s.Close()
	if sent, err := d.Sent(context.Background(), s.URL, time.Minute); err == nil || sent != nil {
		t.Errorf("a server that is gone: %d certificates, error %v", len(sent), err)
	}
}

func TestSigner(t *testing.T) {
	root, other := ca(t, "Test CA", nil), ca(t, "Another CA", nil)
	between := ca(t, "Test CA 2", root)
	own := server(t, between, nil)
	direct := server(t, root, nil)
	old := server(t, root, func(c *x509.Certificate) { c.NotAfter = time.Now().Add(-time.Minute) })
	list := func(all ...*made) (certificates []*x509.Certificate) {
		for _, c := range all {
			certificates = append(certificates, c.Certificate)
		}
		return
	}
	for _, c := range []struct {
		name             string
		sent, candidates []*x509.Certificate
		want             *made
	}{
		{"the root, through what the server sends", list(own, between), list(other, between, root), root},
		{"the root, sent too", list(own, between, root), list(root), root},
		{"the root that signs the server's own", list(direct), list(other, root), root},
		{"not without the CA in between", list(own), list(root), nil},
		// A CA that another signs would verify the server too, but it is not a root to show.
		{"not a CA that is not a root", list(own), list(between), nil},
		{"not another root", list(own, between), list(other), nil},
		{"not for a certificate that is out of date", list(old), list(root), nil},
		{"no candidates", list(own, between), nil, nil},
		{"nothing sent", nil, list(root), nil},
	} {
		got := Signer(c.sent, c.candidates)
		if (got == nil) != (c.want == nil) || (got != nil && !got.Equal(c.want.Certificate)) {
			t.Errorf("%s: got %v", c.name, got != nil)
		}
	}
}

func TestCertificates(t *testing.T) {
	root, own := ca(t, "Test CA", nil), server(t, ca(t, "Another CA", nil), nil)
	key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("not a certificate")})
	broken := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not one either")})
	text := "A CA list\n" + PEM(root.Certificate) + string(key) + string(broken) + "\n# and\n" + PEM(own.Certificate) + "the end"
	all := Certificates([]byte(text))
	if len(all) != 2 || !all[0].Equal(root.Certificate) || !all[1].Equal(own.Certificate) {
		t.Errorf("%d certificates", len(all))
	}
	if all := Certificates([]byte("no certificates")); all != nil {
		t.Errorf("%d certificates in none", len(all))
	}
}

func TestFingerprintAndSubject(t *testing.T) {
	c := certificate(t, nil, func(c *x509.Certificate) {
		c.Subject = pkix.Name{CommonName: "Test\x1b[2J CA\n", Organization: []string{"Example"}}
	})
	sum := sha256.Sum256(c.Raw)
	got := Fingerprint(c.Certificate)
	if !regexp.MustCompile(`^[0-9A-F]{2}(:[0-9A-F]{2}){31}$`).MatchString(got) || strings.ReplaceAll(got, ":", "") != strings.ToUpper(hex.EncodeToString(sum[:])) {
		t.Errorf("fingerprint %q", got)
	}
	if got, want := Subject(c.Certificate), "CN=Test[2J CA,O=Example"; got != want {
		t.Errorf("subject %q, want %q", got, want)
	}
}

func TestRead(t *testing.T) {
	answer := func() *http.Response {
		return &http.Response{Body: http.NoBody, ContentLength: -1}
	}
	if body, err := Read(answer(), 4); err != nil || len(body) != 0 {
		t.Errorf("nothing: %q, error %v", body, err)
	}
	for text, ok := range map[string]bool{"four": true, "fives": false} {
		a := answer()
		a.Body = readCloser{strings.NewReader(text)}
		if body, err := Read(a, 4); (err == nil) != ok || (ok && string(body) != text) {
			t.Errorf("%q: %q, error %v", text, body, err)
		}
	}
}

type readCloser struct{ *strings.Reader }

func (readCloser) Close() error { return nil }
