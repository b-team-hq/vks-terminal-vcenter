// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package release

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/trust"
)

// The tests' servers are on this machine: a proxy that this machine is set to use is not for them.
func TestMain(m *testing.M) {
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		os.Unsetenv(name)
	}
	os.Exit(m.Run())
}

const (
	name    = "vks-terminal-vcenter.yml"
	content = "kind: Package\n"
)

// github is a server with a release's files. first holds, for a file, the HTTP codes it answers
// with before it gives the file; a code of 0 is no answer until the client has given up.
type github struct {
	*httptest.Server
	mu     sync.Mutex
	files  map[string]string
	first  map[string][]int
	asked  []string
	waits  []time.Duration
	gaveUp chan struct{}
	once   sync.Once
	after  func() // runs once a file was asked for
}

func sums(of, file string) string {
	sum := sha256.Sum256([]byte(of))
	return "0000  another-file\n" + hex.EncodeToString(sum[:]) + "  " + file + "\n"
}

func serve(t *testing.T) (*github, *Source) {
	g := &github{
		files:  map[string]string{name: content, "SHA256SUMS": sums(content, name)},
		first:  map[string][]int{},
		gaveUp: make(chan struct{}),
	}
	g.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		file, found := strings.CutPrefix(r.URL.Path, "/releases/download/v1.2.3/")
		g.asked = append(g.asked, file)
		codes := g.first[file]
		if len(codes) > 0 {
			g.first[file] = codes[1:]
		}
		text, ok := g.files[file]
		to := g.files["to "+file]
		if g.after != nil {
			defer g.after()
		}
		g.mu.Unlock()
		switch {
		case len(codes) > 0 && codes[0] == 0:
			<-g.gaveUp
		case len(codes) > 0:
			if codes[0]/100 == 3 {
				w.Header().Set("Location", to)
			}
			w.WriteHeader(codes[0])
		case found && ok:
			fmt.Fprint(w, text)
		default:
			http.NotFound(w, r)
		}
	}))
	release := func() { g.once.Do(func() { close(g.gaveUp) }) }
	t.Cleanup(func() { release(); g.Close() })
	return g, &Source{
		URL:     g.URL + "/releases",
		Product: "VKS Terminal for vCenter",
		Client:  client(&trust.Dialer{}, trust.Only([]*x509.Certificate{g.Certificate()})),
		Wait:    func(d time.Duration) { g.waits = append(g.waits, d); release() },
	}
}

func TestFetch(t *testing.T) {
	const (
		noFile  = "could not download vks-terminal-vcenter.yml from VKS Terminal for vCenter 1.2.3's GitHub release"
		noSums  = "could not download SHA256SUMS from VKS Terminal for vCenter 1.2.3's GitHub release"
		noMatch = "vks-terminal-vcenter.yml does not match the release's SHA256SUMS"
	)
	second := time.Second
	for _, c := range []struct {
		name   string
		change func(g *github, s *Source)
		want   string // the error, or none
		asked  int
		waits  []time.Duration
	}{
		{"a release", func(g *github, s *Source) {}, "", 2, nil},
		{"checksums of files read as binary", func(g *github, s *Source) { g.files["SHA256SUMS"] = sums(content, "*"+name) }, "", 2, nil},
		{"a file that is not the release's", func(g *github, s *Source) { g.files[name] = content + "more\n" }, noMatch, 2, nil},
		{"checksums without the file", func(g *github, s *Source) { g.files["SHA256SUMS"] = sums(content, "another.yml") }, noMatch, 2, nil},
		{"checksums that are empty", func(g *github, s *Source) { g.files["SHA256SUMS"] = "" }, noMatch, 2, nil},
		{"no such release", func(g *github, s *Source) { delete(g.files, name) }, noFile, 1, nil},
		{"no checksums", func(g *github, s *Source) { delete(g.files, "SHA256SUMS") }, noSums, 2, nil},
		{"a refusal", func(g *github, s *Source) { g.first[name] = []int{403, 403} }, noFile, 1, nil},
		{"a server that cannot answer for a moment", func(g *github, s *Source) { g.first[name] = []int{503, 429} }, "", 4, []time.Duration{second, 2 * second}},
		{"a server that cannot answer", func(g *github, s *Source) { g.first["SHA256SUMS"] = []int{500, 502, 503, 504, 500} }, noSums, 5,
			[]time.Duration{second, 2 * second, 4 * second}},
		{"a server that is slow once", func(g *github, s *Source) {
			g.first[name], s.Client.Timeout = []int{0}, 200*time.Millisecond
		}, "", 3, []time.Duration{second}},
		{"a file that is elsewhere", func(g *github, s *Source) {
			g.first[name], g.files["to "+name], g.files["elsewhere"] = []int{302}, g.URL+"/releases/download/v1.2.3/elsewhere", content
		}, "", 3, nil},
		{"a file that is elsewhere, without https", func(g *github, s *Source) {
			plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, content) }))
			t.Cleanup(plain.Close)
			g.first[name], g.files["to "+name] = []int{302, 302}, plain.URL
		}, noFile, 1, nil},
		{"a server that this machine's CAs do not verify", func(g *github, s *Source) { s.Client = Client(&trust.Dialer{}) }, noFile, 0, nil},
	} {
		g, source := serve(t)
		c.change(g, source)
		got, err := source.Fetch(context.Background(), "1.2.3", name)
		if c.want == "" && (err != nil || string(got) != content) {
			t.Errorf("%s: %q, error %v", c.name, got, err)
		}
		if c.want != "" && (err == nil || err.Error() != c.want || got != nil) {
			t.Errorf("%s: %q, error %v; want %q", c.name, got, err, c.want)
		}
		if len(g.asked) != c.asked || !reflect.DeepEqual(g.waits, c.waits) {
			t.Errorf("%s: asked for %v, waited %v; want %d files and %v", c.name, g.asked, g.waits, c.asked, c.waits)
		}
	}
}

func TestFetchStopsWithItsContext(t *testing.T) {
	g, source := serve(t)
	g.first[name] = []int{503, 503, 503, 503}
	ctx, cancel := context.WithCancel(context.Background())
	source.Wait = func(time.Duration) { t.Error("waited for another try of a run that is over") }
	g.after = cancel
	if _, err := source.Fetch(ctx, "1.2.3", name); err == nil || len(g.asked) != 1 {
		t.Errorf("error %v, after asking for %v", err, g.asked)
	}
}

func TestSum(t *testing.T) {
	const text = "aa  one\nbb *two\n\ncc\ndd  three  four\n  ee  five\n"
	for file, want := range map[string]string{"one": "aa", "two": "bb", "three": "dd", "five": "ee", "four": "", "cc": "", "": ""} {
		if got := Sum([]byte(text), file); got != want {
			t.Errorf("Sum(%q) = %q, want %q", file, got, want)
		}
	}
}

func TestSemver(t *testing.T) {
	for version, want := range map[string]bool{
		"0.5.0": true, "1.2.3-rc.1": true, "10.20.30": true,
		"": false, "1.2": false, "v1.2.3": false, "1.2.3+build": false, "1.2.3 ": false, "1.2.3\n": false, "1.2.x": false, "1.2.3-": false,
	} {
		if got := Semver.MatchString(version); got != want {
			t.Errorf("Semver(%q) = %v, want %v", version, got, want)
		}
	}
}
