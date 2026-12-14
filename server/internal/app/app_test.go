// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"golang.org/x/net/websocket"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/identity"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/tokens"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/toolbox"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/wcp"
)

const (
	session  = "vc-session-token-123"
	password = "correct horse"
)

type fakeIdentity struct{}

func (fakeIdentity) Check(_ context.Context, token, privilege string) (identity.User, error) {
	switch {
	case token != session:
		return identity.User{}, identity.ErrSession
	case privilege != "Namespaces.Manage":
		return identity.User{Name: "Administrator@vsphere.local"}, &identity.PrivilegeError{User: "Administrator@vsphere.local", Privilege: privilege}
	}
	return identity.User{Name: "Administrator@vsphere.local", FullName: "Admin"}, nil
}

type fakeSupervisor struct{ subject string }

func (f fakeSupervisor) Login(_ context.Context, user string, pw []byte) (wcp.Token, error) {
	if user != "Administrator@vsphere.local" || string(pw) != password {
		return wcp.Token{}, wcp.ErrUnauthorized
	}
	return wcp.Token{Value: "sv-token-xyz", Subject: f.subject, Expires: time.Now().Add(10 * time.Hour)}, nil
}

func (fakeSupervisor) Cluster(context.Context, wcp.Token, string, string) (wcp.Cluster, error) {
	return wcp.Cluster{}, nil
}

func (fakeSupervisor) Namespaces(context.Context, wcp.Token) ([]string, error) { return nil, nil }

// fakeToolbox records whose tokens were wiped; wipeErr fails the wipe.
type fakeToolbox struct {
	wiped   []string
	wipeErr error
}

func (*fakeToolbox) Ensure(context.Context, string, func(string)) (toolbox.PodInfo, error) {
	return toolbox.PodInfo{}, errors.New("no pods in this test")
}
func (*fakeToolbox) Setup(context.Context, toolbox.PodInfo, []toolbox.File) error { return nil }
func (*fakeToolbox) Shell(context.Context, string, string, int, int) (*websocket.Conn, error) {
	return nil, errors.New("no pods in this test")
}
func (f *fakeToolbox) Wipe(_ context.Context, user string) error {
	f.wiped = append(f.wiped, user)
	return f.wipeErr
}
func (*fakeToolbox) Delete(context.Context, string) error { return nil }

func newApp(subject string) *App {
	return &App{
		Version: "test", Privilege: "Namespaces.Manage",
		Identity: fakeIdentity{}, WCP: fakeSupervisor{subject},
		Toolbox: &fakeToolbox{},
		Store:   tokens.New(nil), Manifest: []byte(`{}`),
		Web: fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}},
	}
}

func call(t *testing.T, h http.Handler, path, token, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("X-VC-Session", token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func signinBody(pw string) string {
	return `{"password":"` + base64.StdEncoding.EncodeToString([]byte(pw)) + `"}`
}

func TestSignInFlow(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	h := newApp("Administrator@vsphere.local").Handler()

	if code, out := call(t, h, "/api/session", "", ""); code != 401 || out["code"] != "session" {
		t.Errorf("no session: %d %v", code, out)
	}
	if code, out := call(t, h, "/api/session", session, ""); code != 200 || out["signedIn"] != false || out["user"] != "Administrator@vsphere.local" {
		t.Errorf("session: %d %v", code, out)
	}
	if code, out := call(t, h, "/api/ticket", session, ""); code != 401 || out["code"] != "signin" {
		t.Errorf("ticket before sign-in: %d %v", code, out)
	}
	if code, out := call(t, h, "/api/signin", session, signinBody("wrong")); code != 401 || out["code"] != "signin" {
		t.Errorf("wrong password: %d %v", code, out)
	}
	if code, _ := call(t, h, "/api/signin", "other", signinBody(password)); code != 401 {
		t.Errorf("sign-in with a bad session: %d", code)
	}
	if code, out := call(t, h, "/api/signin", session, signinBody(password)); code != 200 || out["signedIn"] != true {
		t.Errorf("sign-in: %d %v", code, out)
	}
	if code, out := call(t, h, "/api/ticket", session, ""); code != 200 || len(out["ticket"].(string)) < 40 {
		t.Errorf("ticket: %d %v", code, out)
	}
	if code, out := call(t, h, "/api/signout", session, ""); code != 200 || out["signedIn"] != false {
		t.Errorf("sign-out: %d %v", code, out)
	}
	for _, secret := range []string{password, base64.StdEncoding.EncodeToString([]byte(password)), session, "sv-token-xyz"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the log holds %q:\n%s", secret, logs.String())
		}
	}
}

func TestSignOutWipesThePod(t *testing.T) {
	a := newApp("Administrator@vsphere.local")
	tb := a.Toolbox.(*fakeToolbox)
	h := a.Handler()
	call(t, h, "/api/signin", session, signinBody(password))
	if code, out := call(t, h, "/api/signout", session, ""); code != 200 || out["signedIn"] != false {
		t.Errorf("sign-out: %d %v", code, out)
	}
	if len(tb.wiped) != 1 || tb.wiped[0] != "Administrator@vsphere.local" {
		t.Errorf("wiped %v", tb.wiped)
	}
	// A pod that keeps the tokens is reported, and the server forgets them all the same.
	call(t, h, "/api/signin", session, signinBody(password))
	tb.wipeErr = errors.New("exec refused")
	if code, out := call(t, h, "/api/signout", session, ""); code != 502 || !strings.Contains(out["error"].(string), "still holds your tokens") {
		t.Errorf("failed wipe: %d %v", code, out)
	}
	if code, out := call(t, h, "/api/session", session, ""); code != 200 || out["signedIn"] != false {
		t.Errorf("still signed in after a failed wipe: %d %v", code, out)
	}
}

func TestSignInOtherSubject(t *testing.T) {
	h := newApp("someone@else").Handler()
	if code, _ := call(t, h, "/api/signin", session, signinBody(password)); code != 403 {
		t.Errorf("a token for another user was accepted: %d", code)
	}
}

func TestSignInLimit(t *testing.T) {
	h := newApp("Administrator@vsphere.local").Handler()
	for i := 0; i < tokens.FailedLimit; i++ {
		call(t, h, "/api/signin", session, signinBody("wrong"))
	}
	if code, _ := call(t, h, "/api/signin", session, signinBody(password)); code != 429 {
		t.Errorf("not limited: %d", code)
	}
}

func TestPrivilege(t *testing.T) {
	a := newApp("Administrator@vsphere.local")
	a.Privilege = "Something.Else"
	if code, out := call(t, a.Handler(), "/api/session", session, ""); code != 403 || out["code"] != "privilege" {
		t.Errorf("got %d %v", code, out)
	}
}

func TestPage(t *testing.T) {
	h := newApp("x").Handler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/index.html", nil))
	csp := rec.Header().Get("Content-Security-Policy")
	if rec.Code != 200 || !strings.Contains(csp, "frame-ancestors 'self'") || !strings.Contains(csp, "connect-src 'self';") {
		t.Errorf("page: %d %v", rec.Code, rec.Header())
	}
}

func TestSystemNamespace(t *testing.T) {
	for ns, want := range map[string]bool{"svc-tkg-x": true, "vmware-system-y": true, "kube-system": true, "demo": false} {
		if systemNamespace(ns) != want {
			t.Errorf("%s", ns)
		}
	}
}
