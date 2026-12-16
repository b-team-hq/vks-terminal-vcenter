// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package release downloads a file of a GitHub release of VKS Terminal, and checks it against the
// release's SHA256SUMS.
package release

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/trust"
)

// Semver is a version as VKS Terminal's releases have it: 1.2.3 or 1.2.3-rc.1.
var Semver = regexp.MustCompile(`^[0-9]+[.][0-9]+[.][0-9]+(-[0-9A-Za-z.-]+)?$`)

// The largest file a release has for an installer, and the time a download may take.
const (
	maxFile = 32 << 20
	maxTime = 5 * time.Minute
)

// Source is where a release's files are.
type Source struct {
	// URL is the project's releases page: https://github.com/OWNER/REPOSITORY/releases
	URL string
	// Product is whose releases they are, for the errors: VKS Terminal for vCenter
	Product string
	// Client downloads. Unlike the installers' other clients it follows redirects, to https only:
	// GitHub serves a release's files from another host.
	Client *http.Client
	// Wait waits between tries.
	Wait func(time.Duration)
}

// Client is a client for Source: it verifies servers by this machine's CAs.
func Client(d *trust.Dialer) *http.Client { return client(d, trust.System()) }

func client(d *trust.Dialer, config *tls.Config) *http.Client {
	client := d.Client(config, maxTime)
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		if next.URL.Scheme != "https" {
			return errors.New("a redirect to an address that is not https")
		}
		return nil
	}
	return client
}

// Fetch is the file name of the release of version, checked against that release's SHA256SUMS.
// Its error says which of the two could not be downloaded, or that they do not match.
func (s Source) Fetch(ctx context.Context, version, name string) ([]byte, error) {
	var files [2][]byte
	for i, f := range []string{name, "SHA256SUMS"} {
		body, err := s.get(ctx, fmt.Sprintf("%s/download/v%s/%s", s.URL, version, f))
		if err != nil {
			return nil, fmt.Errorf("could not download %s from %s %s's GitHub release", f, s.Product, version)
		}
		files[i] = body
	}
	sum := sha256.Sum256(files[0])
	if want := Sum(files[1], name); want == "" || want != hex.EncodeToString(sum[:]) {
		return nil, fmt.Errorf("%s does not match the release's SHA256SUMS", name)
	}
	return files[0], nil
}

// Sum is the checksum that sums, the text of a SHA256SUMS file, has for the file name; empty if
// it has none.
func Sum(sums []byte, name string) string {
	lines := bufio.NewScanner(bytes.NewReader(sums))
	for lines.Scan() {
		if fields := strings.Fields(lines.Text()); len(fields) >= 2 && (fields[1] == name || fields[1] == "*"+name) {
			return fields[0]
		}
	}
	return ""
}

// get downloads url, trying up to three more times when the server cannot answer for now.
func (s Source) get(ctx context.Context, url string) ([]byte, error) {
	var err error
	for try, pause := 0, time.Second; ; try, pause = try+1, pause*2 {
		var body []byte
		var again bool
		if body, again, err = s.once(ctx, url); err == nil {
			return body, nil
		}
		if !again || try == 3 || ctx.Err() != nil {
			return nil, err
		}
		s.Wait(pause)
	}
}

// once downloads url; again is whether another try could do better: after a time limit that
// passed, or an answer that says the server cannot answer for now. A refusal, a redirect that is
// not followed and a certificate that does not verify would be the same the next time.
func (s Source) once(ctx context.Context, url string) (body []byte, again bool, err error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, false, err
	}
	answer, err := s.Client.Do(request)
	if err != nil {
		return nil, timedOut(err), err
	}
	if answer.StatusCode != http.StatusOK {
		answer.Body.Close()
		switch answer.StatusCode {
		case http.StatusRequestTimeout, http.StatusTooManyRequests, 500, 502, 503, 504:
			again = true
		}
		return nil, again, fmt.Errorf("HTTP %d", answer.StatusCode)
	}
	if body, err = trust.Read(answer, maxFile); err != nil {
		return nil, timedOut(err), err
	}
	return body, false, nil
}

func timedOut(err error) bool {
	var limit net.Error
	return errors.As(err, &limit) && limit.Timeout()
}
