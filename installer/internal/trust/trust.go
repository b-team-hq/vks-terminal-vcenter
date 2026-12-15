// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package trust is how VKS Terminal's installers connect: over HTTPS only, with every certificate
// verified. A server is verified by this machine's CAs, by the CAs the caller names and no others,
// or by the one key it is known to have. Nothing here follows a redirect: an installer talks to
// the address it was given.
package trust

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Dialer connects, to the addresses --resolve gave in place of the names they are for.
type Dialer struct {
	// UserAgent names the installer to the servers it calls.
	UserAgent string

	to map[string]string // "host:port", in lower case: "address:port"
}

// Resolve takes a --resolve option, HOST:PORT:ADDRESS: connections to HOST:PORT go to ADDRESS.
func (d *Dialer) Resolve(option string) error {
	const usage = "--resolve takes HOST:PORT:IP, such as vcenter.example.com:443:192.0.2.10"
	host, rest, _ := strings.Cut(option, ":")
	port, address, _ := strings.Cut(rest, ":")
	address = strings.TrimSuffix(strings.TrimPrefix(address, "["), "]")
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || host == "" || net.ParseIP(address) == nil {
		return errors.New(usage)
	}
	if d.to == nil {
		d.to = map[string]string{}
	}
	d.to[strings.ToLower(net.JoinHostPort(host, port))] = net.JoinHostPort(address, port)
	return nil
}

func (d *Dialer) dial(ctx context.Context, network, address string) (net.Conn, error) {
	if to, ok := d.to[strings.ToLower(address)]; ok {
		address = to
	}
	return (&net.Dialer{Timeout: 30 * time.Second}).DialContext(ctx, network, address)
}

// Client is an HTTPS client that verifies servers as config says, takes timeout at most for a
// whole exchange, and follows no redirect.
func (d *Dialer) Client(config *tls.Config, timeout time.Duration) *http.Client {
	return &http.Client{
		Transport: agent{d.UserAgent, &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           d.dial,
			TLSClientConfig:       config,
			TLSHandshakeTimeout:   30 * time.Second,
			ResponseHeaderTimeout: timeout,
			MaxIdleConnsPerHost:   2,
			IdleConnTimeout:       30 * time.Second,
		}},
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// agent is a transport for HTTPS only, which names the installer.
type agent struct {
	name string
	next http.RoundTripper
}

func (a agent) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" {
		return nil, fmt.Errorf("%s is not an https address", r.URL.Redacted())
	}
	if a.name != "" && r.Header.Get("User-Agent") == "" {
		r = r.Clone(r.Context())
		r.Header.Set("User-Agent", a.name)
	}
	return a.next.RoundTrip(r)
}

// System verifies a server by this machine's CAs.
func System() *tls.Config { return &tls.Config{MinVersion: tls.VersionTLS12} }

// Only verifies a server by these CAs, and no others.
func Only(cas []*x509.Certificate) *tls.Config {
	pool := x509.NewCertPool()
	for _, ca := range cas {
		pool.AddCert(ca)
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
}

// Pinned verifies a server by its key alone: the public key of certificate, which the server is
// known to have. Its name, its dates and who signed it do not count.
func Pinned(certificate *x509.Certificate) *tls.Config {
	want := sha256.Sum256(certificate.RawSubjectPublicKeyInfo)
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, // VerifyConnection is the check
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 || sha256.Sum256(state.PeerCertificates[0].RawSubjectPublicKeyInfo) != want {
				return errors.New("the server does not have the expected key")
			}
			return nil
		},
	}
}

// Sent is the certificates the server at url sends, its own first, taken without verifying them:
// for showing what would be trusted, never for trusting it. The connection ends once the server
// has sent them, so nothing is asked of a server that is not verified, and nothing is sent to it.
func (d *Dialer) Sent(ctx context.Context, url string, timeout time.Duration) ([]*x509.Certificate, error) {
	var (
		lock sync.Mutex
		sent []*x509.Certificate
	)
	seen := errors.New("the certificates are read")
	client := d.Client(&tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, // nothing here is trusted: see above
		VerifyConnection: func(state tls.ConnectionState) error {
			lock.Lock()
			defer lock.Unlock()
			sent = state.PeerCertificates
			return seen
		},
	}, timeout)
	defer client.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	answer, err := client.Do(request)
	if err == nil { // not reached: the handshake above never succeeds
		answer.Body.Close()
		err = errors.New("no certificate")
	}
	lock.Lock()
	defer lock.Unlock()
	if len(sent) == 0 {
		return nil, err
	}
	return sent, nil
}

// Signer is the root CA among candidates that, alone, verifies the first of sent (a server's own
// certificate) through the rest of sent; nil if none does. Only a self-signed candidate counts, so
// that what is shown as the root CA is one.
func Signer(sent, candidates []*x509.Certificate) *x509.Certificate {
	if len(sent) == 0 {
		return nil
	}
	between := x509.NewCertPool()
	for _, c := range sent[1:] {
		between.AddCert(c)
	}
	for _, candidate := range candidates {
		if string(candidate.RawSubject) != string(candidate.RawIssuer) || candidate.CheckSignatureFrom(candidate) != nil {
			continue
		}
		root := x509.NewCertPool()
		root.AddCert(candidate)
		if _, err := sent[0].Verify(x509.VerifyOptions{Roots: root, Intermediates: between}); err == nil {
			return candidate
		}
	}
	return nil
}

// Certificates is every certificate in PEM text. What is not a certificate, or cannot be read as
// one, is left out.
func Certificates(text []byte) []*x509.Certificate {
	var all []*x509.Certificate
	for {
		var block *pem.Block
		if block, text = pem.Decode(text); block == nil {
			return all
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		if c, err := x509.ParseCertificate(block.Bytes); err == nil {
			all = append(all, c)
		}
	}
}

// PEM is a certificate as PEM text.
func PEM(c *x509.Certificate) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))
}

// Fingerprint is a certificate's SHA-256 fingerprint, as browsers and openssl show it: AB:CD:...
func Fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	return strings.Join(parts, ":")
}

// Subject is a certificate's name, safe to show: a certificate that is not trusted yet could name
// itself in characters that move the cursor.
func Subject(c *x509.Certificate) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, c.Subject.String())
}

// Read is the body of an answer, limit bytes of it at most: an answer longer than that is an error.
func Read(answer *http.Response, limit int64) ([]byte, error) {
	defer answer.Body.Close()
	body, err := io.ReadAll(io.LimitReader(answer.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("an answer of more than %d bytes", limit)
	}
	return body, nil
}
