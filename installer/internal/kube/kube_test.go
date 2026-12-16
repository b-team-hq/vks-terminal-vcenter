// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/trust"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/vsphere"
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

// serve is a server that answers as a Supervisor does, its address, and a client that verifies it.
func serve(t *testing.T, login string) (*httptest.Server, string, *http.Client) {
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch call := r.Method + " " + r.URL.RequestURI(); {
		case call == "POST /wcp/login" && r.Header.Get("Authorization") == vsphere.Basic(user, password):
			fmt.Fprint(w, login)
		case call == "POST /wcp/login":
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"message": "Unauthorized"}`)
		case r.Header.Get("Authorization") != "Bearer a-token" || r.Header.Get("Accept") != "application/json":
			w.WriteHeader(http.StatusUnauthorized)
		case call == "GET /api/v1/namespaces/ns/pods?labelSelector=a%3Db":
			fmt.Fprint(w, `{"items": []}`)
		case call == "DELETE /api/v1/namespaces/ns/pods/one":
			// Only the pod that was read is deleted: the delete names its UID, and no other has it.
			options, _ := io.ReadAll(r.Body)
			if r.Header.Get("Content-Type") != "application/json" ||
				string(options) != `{"apiVersion":"v1","kind":"DeleteOptions","preconditions":{"uid":"uid-1"}}` {
				w.WriteHeader(http.StatusConflict)
				fmt.Fprint(w, `{"kind": "Status", "message": "the UID in the precondition does not match"}`)
				return
			}
			w.WriteHeader(http.StatusAccepted)
		case call == "GET /api/v1/namespaces/ns/secrets":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"kind": "Status", "message": "secrets is forbidden"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"kind": "Status", "message": "not found"}`)
		}
	}))
	t.Cleanup(s.Close)
	return s, strings.TrimPrefix(s.URL, "https://"), (&trust.Dialer{}).Client(trust.Only([]*x509.Certificate{s.Certificate()}), time.Minute)
}

func TestLogin(t *testing.T) {
	ctx := context.Background()
	for login, want := range map[string]string{
		`{"session_id": "a-token"}`: "",
		`{"session_id": ""}`:        "the Supervisor did not accept the sign-in of USER",
		`{"session_id": "a\nb"}`:    "the Supervisor did not accept the sign-in of USER",
		`{"session_id": 5}`:         "the Supervisor did not accept the sign-in of USER",
		`{}`:                        "the Supervisor did not accept the sign-in of USER",
		`<html>`:                    "the Supervisor did not accept the sign-in of USER",
	} {
		_, endpoint, client := serve(t, login)
		c, err := Login(ctx, client, endpoint, user, password)
		if want = strings.ReplaceAll(want, "USER", user); (err == nil) != (want == "") || (err != nil && err.Error() != want) || (c == nil) != (err != nil) {
			t.Errorf("%s: error %v, want %q", login, err, want)
		}
	}
	s, endpoint, client := serve(t, `{"session_id": "a-token"}`)
	if _, err := Login(ctx, client, endpoint, user, "another"); err == nil || err.Error() != "the Supervisor did not accept the sign-in of "+user {
		t.Errorf("a wrong password: error %v", err)
	}
	const unreachable = "could not reach the Supervisor at ENDPOINT, or vCenter's roots do not verify it"
	// Another CA than the one that signs it: vCenter's roots do not verify this Supervisor.
	other := httptest.NewTLSServer(http.NotFoundHandler())
	defer other.Close()
	stranger := (&trust.Dialer{}).Client(trust.Only([]*x509.Certificate{}), time.Minute)
	if _, err := Login(ctx, stranger, endpoint, user, password); err == nil || err.Error() != strings.ReplaceAll(unreachable, "ENDPOINT", endpoint) {
		t.Errorf("a Supervisor that is not verified: error %v", err)
	}
	s.Close()
	if _, err := Login(ctx, client, endpoint, user, password); err == nil || err.Error() != strings.ReplaceAll(unreachable, "ENDPOINT", endpoint) {
		t.Errorf("a Supervisor that is gone: error %v", err)
	}
}

func TestCalls(t *testing.T) {
	ctx := context.Background()
	s, endpoint, client := serve(t, `{"session_id": "a-token"}`)
	c, err := Login(ctx, client, endpoint, user, password)
	if err != nil {
		t.Fatal(err)
	}
	if a, ok := c.Get(ctx, "/api/v1/namespaces/ns/pods?labelSelector=a%3Db"); !ok || !a.OK() || string(a.Body) != `{"items": []}` {
		t.Errorf("pods: %v %v", a, ok)
	}
	// Nothing there is an answer too, and says so with no body to mistake for an object.
	if a, ok := c.Get(ctx, "/api/v1/namespaces/ns/pods/none"); !ok || a.OK() || a.Code != 404 || a.Body != nil {
		t.Errorf("no pod: %v %v", a, ok)
	}
	if a, ok := c.Get(ctx, "/api/v1/namespaces/ns/secrets"); ok || a.Unsure() || a.Why() != "HTTP 403 secrets is forbidden" {
		t.Errorf("secrets: %v %v, %s", a, ok, a.Why())
	}
	if a := c.Delete(ctx, "/api/v1/namespaces/ns/pods/one", "uid-1"); !a.OK() || a.Code != 202 {
		t.Errorf("delete: %v", a)
	}
	// Another object that has the name by now stays: the Supervisor refuses, and says why.
	if a := c.Delete(ctx, "/api/v1/namespaces/ns/pods/one", "uid-2"); a.Code != 409 || a.Unsure() || a.Why() != "HTTP 409 the UID in the precondition does not match" {
		t.Errorf("delete of another object of the name: %v, %s", a, a.Why())
	}
	// A delete that names no UID would delete whatever has the name: it is not sent.
	if a := c.Delete(ctx, "/api/v1/namespaces/ns/pods/one", ""); a.Code != 0 {
		t.Errorf("delete without a UID: %v", a)
	}
	s.Close()
	if a, ok := c.Get(ctx, "/api/v1/namespaces/ns/pods/none"); ok || a.Code != 0 || !a.Unsure() || a.Why() != "HTTP 000" {
		t.Errorf("a Supervisor that is gone: %v %v, %s", a, ok, a.Why())
	}
}

func TestWhy(t *testing.T) {
	long := strings.Repeat("x", 300)
	for _, c := range []struct {
		answer Answer
		why    string
		unsure bool
	}{
		{Answer{403, []byte(`{"message": "made-up refusal 403"}`)}, "HTTP 403 made-up refusal 403", false},
		{Answer{503, []byte(`<html>Service Unavailable</html>`)}, "HTTP 503", true},
		{Answer{429, nil}, "HTTP 429", true},
		{Answer{500, []byte(`{"message": 5}`)}, "HTTP 500", true},
		{Answer{409, []byte("{\"message\": \"one\\ntwo\\u001b[2J\"}")}, "HTTP 409 one two [2J", false},
		{Answer{422, []byte(`{"message": "` + long + `"}`)}, "HTTP 422 " + long[:200], false},
		{Answer{0, nil}, "HTTP 000", true},
		{Answer{200, nil}, "HTTP 200", false},
		{Answer{404, nil}, "HTTP 404", false},
	} {
		if got := c.answer.Why(); got != c.why || c.answer.Unsure() != c.unsure {
			t.Errorf("%d: %q, unsure %v; want %q, %v", c.answer.Code, got, c.answer.Unsure(), c.why, c.unsure)
		}
	}
}
