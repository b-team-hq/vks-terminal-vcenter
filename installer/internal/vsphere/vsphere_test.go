// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package vsphere

import (
	"context"
	"crypto/x509"
	"fmt"
	"io"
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
	user     = "administrator@vsphere.local"
	password = "made-up"
)

// vcenter is a server that answers as vCenter does. first holds, for "METHOD /path", the HTTP
// codes it answers with before its usual answer; answers holds usual answers of the test's own.
type vcenter struct {
	*httptest.Server
	mu       sync.Mutex
	versions string
	first    map[string][]int
	answers  map[string]string
	calls    []string // each call: its method, its path, the session it came with and what it sent
	waits    []time.Duration
}

func serve(t *testing.T) (*vcenter, *Client) {
	v := &vcenter{
		versions: "<namespaces><namespace><name>urn:vim25</name><version>9.1.0.0</version><priorVersions><version>9.0.0.0</version></priorVersions></namespace></namespaces>",
		first:    map[string][]int{},
		answers:  map[string]string{},
	}
	v.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		defer v.mu.Unlock()
		sent, _ := io.ReadAll(r.Body)
		call := r.Method + " " + r.URL.RequestURI()
		for _, more := range []string{r.Header.Get("vmware-api-session-id"), string(sent)} {
			if more != "" {
				call += " " + more
			}
		}
		v.calls = append(v.calls, call)
		call = r.Method + " " + r.URL.RequestURI()
		if codes := v.first[call]; len(codes) > 0 {
			v.first[call] = codes[1:]
			w.WriteHeader(codes[0])
			fmt.Fprintf(w, `{"message": "made-up refusal %d"}`, codes[0])
			return
		}
		if answer, ok := v.answers[call]; ok {
			fmt.Fprint(w, answer)
			return
		}
		switch call {
		case "GET /sdk/vimServiceVersions.xml":
			fmt.Fprint(w, v.versions)
		case "POST /api/session":
			if r.Header.Get("Authorization") != Basic(user, password) {
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `{"error_type": "UNAUTHENTICATED"}`)
				return
			}
			fmt.Fprint(w, `"rest-session"`)
		case "POST /sdk/vim25/9.1.0.0/SessionManager/SessionManager/Login":
			w.Header().Set("vmware-api-session-id", "vim-session")
			fmt.Fprint(w, `{"_typeName": "UserSession"}`)
		case "POST /sdk/vim25/9.1.0.0/SessionManager/SessionManager/Logout", "DELETE /api/session":
		case "GET /api/thing":
			fmt.Fprint(w, `{"a": 1}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(v.Close)
	return v, &Client{
		Host: strings.TrimPrefix(v.URL, "https://"),
		HTTP: (&trust.Dialer{}).Client(trust.Only([]*x509.Certificate{v.Certificate()}), time.Minute),
		Wait: func(d time.Duration) { v.waits = append(v.waits, d) },
	}
}

// called is the calls since the last time it was asked.
func (v *vcenter) called() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	calls := v.calls
	v.calls = nil
	return calls
}

func same(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

func TestSessions(t *testing.T) {
	ctx := context.Background()
	v, c := serve(t)
	if err := c.Login(ctx, user, password); err != nil {
		t.Fatal(err)
	}
	same(t, "signing in", v.called(), []string{
		"GET /sdk/vimServiceVersions.xml",
		"POST /api/session",
		`POST /sdk/vim25/9.1.0.0/SessionManager/SessionManager/Login {"password":"made-up","userName":"administrator@vsphere.local"}`,
	})
	if answer, err := c.API(ctx, http.MethodGet, "/thing", nil); err != nil || !answer.OK() || string(answer.Body) != `{"a": 1}` {
		t.Errorf("API: %v, error %v", answer, err)
	}
	if _, err := c.API(ctx, http.MethodPatch, "/thing?action=deactivate", map[string]int{"n": 1}); err != nil {
		t.Error(err)
	}
	if body, err := c.VIM(ctx, "ExtensionManager", "FindExtension", nil); err == nil || body != nil ||
		!strings.HasPrefix(err.Error(), "vCenter refused FindExtension: HTTP 404") {
		t.Errorf("VIM: %q, error %v", body, err)
	}
	same(t, "calls", v.called(), []string{
		"GET /api/thing rest-session",
		`PATCH /api/thing?action=deactivate rest-session {"n":1}`,
		"POST /sdk/vim25/9.1.0.0/ExtensionManager/ExtensionManager/FindExtension vim-session {}",
	})
	// Signing out ends both sessions, once, however often it is asked.
	done := make(chan bool)
	for range 2 {
		go func() { c.Logout(); done <- true }()
	}
	<-done
	<-done
	c.Logout()
	same(t, "signing out", v.called(), []string{
		"POST /sdk/vim25/9.1.0.0/SessionManager/SessionManager/Logout vim-session",
		"DELETE /api/session rest-session",
	})
}

func TestLoginRefused(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		change func(v *vcenter)
		want   string
		ends   []string // the sessions it ends when it signs out
	}{
		{"a wrong password", func(v *vcenter) { v.answers["POST /api/session"] = `{"error_type": "UNAUTHENTICATED"}` },
			"vCenter did not accept the user name or password", nil},
		{"no session", func(v *vcenter) { v.answers["POST /api/session"] = `""` }, "vCenter did not accept the user name or password", nil},
		{"an answer that is not JSON", func(v *vcenter) { v.answers["POST /api/session"] = `<html>` }, "could not sign in to vCenter at HOST", nil},
		{"a session that cannot go in a header", func(v *vcenter) { v.answers["POST /api/session"] = `"a b\r\nc"` }, "no session in vCenter's reply", nil},
		{"no API release", func(v *vcenter) { v.versions = "<html>" }, "vCenter at HOST did not give its API release", nil},
		{"an empty API release", func(v *vcenter) { v.versions = "<version></version>" }, "vCenter at HOST did not give its API release", nil},
		{"no VI/JSON session", func(v *vcenter) { v.answers["POST /sdk/vim25/9.1.0.0/SessionManager/SessionManager/Login"] = `{}` },
			"vCenter VI/JSON sign-in returned no session", []string{"DELETE /api/session rest-session"}},
	} {
		v, client := serve(t)
		c.change(v)
		err := client.Login(ctx, user, password)
		if want := strings.ReplaceAll(c.want, "HOST", client.Host); err == nil || err.Error() != want {
			t.Errorf("%s: error %v, want %q", c.name, err, want)
		}
		v.called()
		client.Logout()
		same(t, c.name+", signing out", v.called(), c.ends)
	}
	v, client := serve(t)
	v.Close()
	if err := client.Login(ctx, user, password); err == nil || !strings.HasPrefix(err.Error(), "could not reach vCenter at "+client.Host+": ") {
		t.Errorf("a vCenter that is gone: error %v", err)
	}
	if _, err := client.API(ctx, http.MethodGet, "/thing", nil); err == nil || !strings.HasPrefix(err.Error(), "could not reach vCenter at "+client.Host+": ") ||
		strings.Contains(err.Error(), "https://") {
		t.Errorf("a vCenter that is gone: error %v", err)
	}
}

func TestExists(t *testing.T) {
	ctx := context.Background()
	ten := 10 * time.Second
	always := func(code int) (codes []int) {
		for range 20 {
			codes = append(codes, code)
		}
		return
	}
	for _, c := range []struct {
		name  string
		first []int
		want  bool
		err   string
		calls int
		waits int
	}{
		{"there", nil, true, "", 1, 0},
		{"not there", []int{404}, false, "", 1, 0},
		{"there, once vCenter can say", []int{503, 429, 500}, true, "", 4, 3},
		{"not there, once vCenter can say", []int{502, 404}, false, "", 2, 1},
		{"a vCenter that cannot say for two minutes", always(503), false,
			`could not tell whether /thing is there: vCenter answered HTTP 503 made-up refusal 503`, 12, 11},
		{"a refusal", always(403), false, `could not tell whether /thing is there: vCenter answered HTTP 403 made-up refusal 403`, 1, 0},
		{"a refusal after a while", []int{503, 401}, false, `could not tell whether /thing is there: vCenter answered HTTP 401 made-up refusal 401`, 2, 1},
	} {
		v, client := serve(t)
		v.first["GET /api/thing"] = c.first
		got, answer, err := client.Exists(ctx, "/thing")
		if got != c.want || (err == nil) != (c.err == "") || (err != nil && err.Error() != c.err) {
			t.Errorf("%s: %v, error %v", c.name, got, err)
		}
		if got && string(answer.Body) != `{"a": 1}` {
			t.Errorf("%s: answer %q", c.name, answer.Body)
		}
		if calls := len(v.called()); calls != c.calls || len(v.waits) != c.waits {
			t.Errorf("%s: %d calls and %d waits, want %d and %d", c.name, calls, len(v.waits), c.calls, c.waits)
		}
		for _, wait := range v.waits {
			if wait != ten {
				t.Errorf("%s: waited %v", c.name, wait)
			}
		}
	}
	v, client := serve(t)
	v.Close()
	if got, _, err := client.Exists(ctx, "/thing"); got || err == nil || len(v.waits) != 0 {
		t.Errorf("a vCenter that is gone: %v, error %v, %d waits", got, err, len(v.waits))
	}
}

func TestSupervisors(t *testing.T) {
	ctx := context.Background()
	const list = "GET /api/vcenter/namespace-management/supervisors/summaries"
	v, client := serve(t)
	v.answers[list] = `{"items": [
		{"supervisor": "sup-1", "info": {"name": "one", "APIEndpoint": "192.0.2.1"}},
		{"supervisor": "sup-2", "info": {"name": "two"}},
		{"info": 5}, "another shape"]}`
	got, err := client.Supervisors(ctx)
	want := []Supervisor{{"sup-1", "one", "192.0.2.1"}, {"sup-2", "two", ""}, {}, {}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%v, error %v", got, err)
	}
	v.answers[list] = `{"items": []}`
	if got, err := client.Supervisors(ctx); err != nil || len(got) != 0 {
		t.Errorf("none: %v, error %v", got, err)
	}
	for answer, want := range map[string]string{
		`[]`:              "vCenter's list of Supervisors is not one this installer knows: []",
		`{"items": null}`: `vCenter's list of Supervisors is not one this installer knows: {"items": null}`,
		`<html>`:          "vCenter's list of Supervisors is not one this installer knows: <html>",
	} {
		v.answers[list] = answer
		if _, err := client.Supervisors(ctx); err == nil || err.Error() != want {
			t.Errorf("%s: error %v", answer, err)
		}
	}
	v.first[list] = []int{403}
	if _, err := client.Supervisors(ctx); err == nil || err.Error() != `vCenter lists no Supervisors: HTTP 403 made-up refusal 403` {
		t.Errorf("refused: error %v", err)
	}
}

func TestTrustedRoots(t *testing.T) {
	ctx := context.Background()
	const chains = "GET /api/vcenter/certificate-management/vcenter/trusted-root-chains"
	one, two := "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----", "-----BEGIN CERTIFICATE-----\nMIIC\n-----END CERTIFICATE-----\n"
	v, client := serve(t)
	v.answers[chains] = `[{"chain": "a/b"}, {"chain": "gone"}, {"other": 1}, {"chain": "c"}]`
	v.answers[chains+"/a%2Fb"] = fmt.Sprintf(`{"cert_chain": {"cert_chain": [%q, {"not": "text"}, %q]}}`, one, two)
	v.answers[chains+"/c"] = `{"cert_chain": {"cert_chain": []}}`
	got, err := client.TrustedRoots(ctx)
	if want := one + "\n" + two + "\n"; err != nil || got != want {
		t.Errorf("%q, error %v", got, err)
	}
	for _, list := range []string{`[]`, `[{"chain": "gone"}]`, `{"message": "no"}`, `<html>`} {
		v.answers[chains] = list
		if got, err := client.TrustedRoots(ctx); err == nil || err.Error() != "vCenter returned no trusted root certificates" || got != "" {
			t.Errorf("%s: %q, error %v", list, got, err)
		}
	}
}

func TestHead(t *testing.T) {
	a := Answer{Code: 204, Body: []byte("abcdef")}
	if !a.OK() || a.Head(3) != "abc" || a.Head(6) != "abcdef" || a.Head(300) != "abcdef" || (Answer{Code: 300}).OK() || (Answer{}).OK() {
		t.Error("Head or OK is wrong")
	}
	for token, want := range map[string]bool{"abc.DEF-123_~+/=": true, "": false, "a b": false, "a\r\nb": false, "a\"b": false} {
		if TokenOK(token) != want {
			t.Errorf("TokenOK(%q) = %v", token, !want)
		}
	}
}

func TestWhy(t *testing.T) {
	for _, c := range []struct {
		code       int
		body, want string
	}{
		// vCenter's own message, the first of them.
		{400, `{"error_type":"INVALID_ARGUMENT","messages":[{"id":"x","default_message":"The service account is not ready.","args":[]},{"default_message":"second"}]}`,
			"HTTP 400 The service account is not ready."},
		{403, `{"message": "made-up refusal 403"}`, "HTTP 403 made-up refusal 403"},
		{401, `{"error_description":"no session"}`, "HTTP 401 no session"},
		// No message: what kind of error it is.
		{404, `{"error_type":"NOT_FOUND","messages":[]}`, "HTTP 404 NOT_FOUND"},
		{500, `{"error":"broken"}`, "HTTP 500 broken"},
		// Nothing that says why: the code alone.
		{503, ``, "HTTP 503"}, {503, `{}`, "HTTP 503"}, {502, `null`, "HTTP 502"}, {0, ``, "HTTP 000"},
		{404, `{"error_type":null,"messages":[]}`, "HTTP 404"},
		// Not an answer of vCenter's own: its start, as it came, on one line.
		{502, "<html>\n<body>Bad Gateway</body>", "HTTP 502 <html> <body>Bad Gateway</body>"},
		{500, `{"value":{"messages":[{"default_message":"older API"}]}}`, `HTTP 500 {"value":{"messages":[{"default_message":"older API"}]}}`},
		{500, `["a"]`, `HTTP 500 ["a"]`},
		{500, `{"message": "one\ntwo\u0007"}`, "HTTP 500 one two"},
	} {
		if got := (Answer{c.code, []byte(c.body)}).Why(); got != c.want {
			t.Errorf("Why of %d %q = %q, want %q", c.code, c.body, got, c.want)
		}
	}
	long := Answer{500, []byte(`{"message":"` + strings.Repeat("é", 400) + `"}`)}
	if got := long.Why(); got != "HTTP 500 "+strings.Repeat("é", 150) {
		t.Errorf("a long message is cut to %d bytes: %q", len(got), got)
	}
}
