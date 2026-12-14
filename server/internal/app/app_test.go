// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"golang.org/x/net/websocket"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/identity"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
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

// fakeToolbox records whose tokens were wiped; wipeErr fails the wipe. users are the owners of
// its pods.
type fakeToolbox struct {
	wiped   []string
	wipeErr error
	users   []string
	// usersErr fails listing the pods.
	usersErr error
	// writing, if set, is called while a setup writes into the pod.
	writing func()
}

func (f *fakeToolbox) Users(context.Context) ([]string, error) { return f.users, f.usersErr }

func (*fakeToolbox) Ensure(context.Context, string, func(string)) (toolbox.PodInfo, error) {
	return toolbox.PodInfo{}, errors.New("no pods in this test")
}
func (f *fakeToolbox) Setup(context.Context, toolbox.PodInfo, []toolbox.File) error {
	if f.writing != nil {
		f.writing()
	}
	return nil
}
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

// discovery is a Supervisor whose vSphere Namespace list and clusters fail on demand.
type discovery struct {
	nsErr      error
	clusterErr map[string]error // by <namespace>/<name>
}

func (discovery) Login(context.Context, string, []byte) (wcp.Token, error) {
	return wcp.Token{}, errors.New("no sign-in in this test")
}

func (d discovery) Cluster(_ context.Context, _ wcp.Token, ns, name string) (wcp.Cluster, error) {
	if err := d.clusterErr[ns+"/"+name]; err != nil {
		return wcp.Cluster{}, err
	}
	return wcp.Cluster{Server: "https://" + name + ":6443", CA: []byte(name + "-ca"),
		Token: wcp.Token{Value: name + "-token"}}, nil
}

func (d discovery) Namespaces(context.Context, wcp.Token) ([]string, error) {
	if d.nsErr != nil {
		return nil, d.nsErr
	}
	return []string{"ns1", "ns2", "ns3", "svc-x"}, nil
}

// TestAccess checks that only an answer drops a context: what cannot be read is kept.
func TestAccess(t *testing.T) {
	// The Supervisor's API: ns1 has cluster a, ns2 fails, ns3 is forbidden.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apis/cluster.x-k8s.io/v1beta1/namespaces/ns1/clusters":
			w.Write([]byte(`{"items":[{"metadata":{"name":"a"}}]}`))
		case "/apis/cluster.x-k8s.io/v1beta1/namespaces/ns3/clusters":
			http.Error(w, `{"kind":"Status","code":403}`, http.StatusForbidden)
		default:
			http.Error(w, `{"kind":"Status","code":500}`, http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	k, err := kube.New(srv.URL, ca, func() (string, error) { return "sa", nil })
	if err != nil {
		t.Fatal(err)
	}
	sv := wcp.Token{Value: "sv-token"}
	prev := toolbox.Access{
		Namespaces: []string{"ns1", "ns2", "old"},
		Clusters: []toolbox.Cluster{
			{Namespace: "ns1", Name: "a"}, {Namespace: "ns2", Name: "b"},
			{Namespace: "ns3", Name: "c"}, {Namespace: "old", Name: "d"},
		},
	}
	names := func(acc toolbox.Access) string {
		var out []string
		for _, c := range acc.Clusters {
			out = append(out, fmt.Sprintf("%s/%s:%s:%v", c.Namespace, c.Name, c.Token, c.KeepToken))
		}
		sort.Strings(out)
		return strings.Join(acc.Namespaces, ",") + " " + strings.Join(out, " ")
	}
	run := func(d discovery, prev *toolbox.Access) (toolbox.Access, bool, []string) {
		var notices []string
		a := &App{WCP: d, Kube: k}
		acc, complete := a.access(context.Background(), sv, prev, func(s string) { notices = append(notices, s) })
		return acc, complete, notices
	}

	// ns2's clusters cannot be listed: its cluster b is kept with the pod's token. ns3's are
	// forbidden and old is no longer listed: c and d go.
	acc, complete, notices := run(discovery{}, &prev)
	if got := names(acc); got != "ns1,ns2,ns3 ns1/a:a-token:false ns2/b::true" || complete || len(notices) != 1 {
		t.Errorf("got %s, complete %v, notices %q", got, complete, notices)
	}
	// Without a pod to keep anything in, nothing is kept.
	acc, _, _ = run(discovery{}, nil)
	if got := names(acc); got != "ns1,ns2,ns3 ns1/a:a-token:false" {
		t.Errorf("without prev: %s", got)
	}
	// Cluster a's token cannot be had: a is kept.
	acc, complete, _ = run(discovery{clusterErr: map[string]error{"ns1/a": errors.New("timeout")}}, &prev)
	if got := names(acc); got != "ns1,ns2,ns3 ns1/a::true ns2/b::true" || complete {
		t.Errorf("failed cluster: %s, complete %v", got, complete)
	}
	// The vSphere Namespaces cannot be listed: everything is kept.
	acc, complete, notices = run(discovery{nsErr: errors.New("503")}, &prev)
	if got := names(acc); got != "ns1,ns2,old ns1/a::true ns2/b::true ns3/c::true old/d::true" || complete ||
		len(notices) != 1 || !strings.Contains(notices[0], "kept") {
		t.Errorf("failed list: %s, complete %v, notices %q", got, complete, notices)
	}
	if acc.Supervisor.Token != "sv-token" {
		t.Error("the supervisor token was not given")
	}
}

func TestSignOutDuringSetup(t *testing.T) {
	a := newApp("Administrator@vsphere.local")
	h := a.Handler()
	call(t, h, "/api/signin", session, signinBody(password))
	user := "Administrator@vsphere.local"
	tok, _ := a.Store.Get(user)
	// A terminal read the token, then the user signed out before its setup wrote it.
	call(t, h, "/api/signout", session, "")
	if err := a.setup(context.Background(), user, tok, toolbox.PodInfo{Name: "p", UID: "u"}, nil, toolbox.Access{}, true); !errors.Is(err, errSignedOut) {
		t.Errorf("setup after sign-out: %v", err)
	}
	if st := a.Store.Setup(user); st.Session != "" {
		t.Errorf("setup recorded after sign-out: %+v", st)
	}
	// Signed in again with a new token: the old one is not written either.
	call(t, h, "/api/signin", session, signinBody(password))
	if err := a.setup(context.Background(), user, wcp.Token{Value: "older"}, toolbox.PodInfo{}, nil, toolbox.Access{}, true); !errors.Is(err, errSignedOut) {
		t.Errorf("setup with a replaced token: %v", err)
	}
	if err := a.setup(context.Background(), user, tok, toolbox.PodInfo{UID: "u"}, nil, toolbox.Access{}, true); err != nil {
		t.Errorf("setup with the current token: %v", err)
	}
}

// TestSignOutWhileSetupWrites signs out while a setup is writing the pod: the sign-out waits for
// it, then wipes the pod once, and the server keeps nothing of the setup (V01).
func TestSignOutWhileSetupWrites(t *testing.T) {
	a := newApp("Administrator@vsphere.local")
	tb := a.Toolbox.(*fakeToolbox)
	h := a.Handler()
	user := "Administrator@vsphere.local"
	call(t, h, "/api/signin", session, signinBody(password))
	tok, _ := a.Store.Get(user)
	writing, release := make(chan struct{}), make(chan struct{})
	tb.writing = func() { close(writing); <-release }
	setupDone := make(chan error, 1)
	go func() {
		setupDone <- a.setup(context.Background(), user, tok, toolbox.PodInfo{Name: "p", UID: "u"}, nil, toolbox.Access{}, true)
	}()
	<-writing
	tb.writing = nil
	signedOut := make(chan struct{})
	go func() {
		call(t, h, "/api/signout", session, "")
		close(signedOut)
	}()
	time.Sleep(50 * time.Millisecond)
	close(release)
	if err := <-setupDone; !errors.Is(err, errSignedOut) {
		t.Errorf("setup that finished after a sign-out: %v", err)
	}
	<-signedOut
	if _, ok := a.Store.Get(user); ok {
		t.Error("still signed in")
	}
	if st := a.Store.Setup(user); st.PodUID != "" || st.Session != "" || !st.Written.IsZero() {
		t.Errorf("the server kept the setup: %+v", st)
	}
	if len(tb.wiped) != 1 {
		t.Errorf("wiped %v, want once", tb.wiped)
	}
	// A new sign-in's setup is recorded.
	call(t, h, "/api/signin", session, signinBody(password))
	tok, _ = a.Store.Get(user)
	if err := a.setup(context.Background(), user, tok, toolbox.PodInfo{Name: "p", UID: "u"}, nil, toolbox.Access{}, true); err != nil {
		t.Fatalf("setup after signing in again: %v", err)
	}
	if st := a.Store.Setup(user); st.PodUID != "u" || st.Session != tokens.Digest(tok.Value) || strings.Contains(fmt.Sprintf("%+v", st), tok.Value) {
		t.Errorf("setup after signing in again: %+v", st)
	}
}

func TestSignOutWaitsForSetup(t *testing.T) {
	a := newApp("Administrator@vsphere.local")
	tb := a.Toolbox.(*fakeToolbox)
	h := a.Handler()
	call(t, h, "/api/signin", session, signinBody(password))
	// A setup under way holds the pod: the sign-out's wipe comes after it.
	unlock := a.Store.LockPod("Administrator@vsphere.local")
	done := make(chan struct{})
	go func() {
		call(t, h, "/api/signout", session, "")
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	if len(tb.wiped) != 0 {
		t.Error("wiped while a setup held the pod")
	}
	unlock()
	<-done
	if len(tb.wiped) != 1 {
		t.Errorf("wiped %v", tb.wiped)
	}
}

func TestSignOutEndsTerminals(t *testing.T) {
	a := newApp("Administrator@vsphere.local")
	h := a.Handler()
	call(t, h, "/api/signin", session, signinBody(password))
	ended := make(chan string, 4)
	untrack := a.Store.Track("Administrator@vsphere.local", func(why string) { ended <- why })
	a.Store.Track("someone@else", func(why string) { ended <- "other: " + why })
	call(t, h, "/api/signout", session, "")
	if why := <-ended; !strings.Contains(why, "signed out") {
		t.Errorf("ended: %s", why)
	}
	untrack()
	call(t, h, "/api/signin", session, signinBody(password))
	call(t, h, "/api/signout", session, "")
	time.Sleep(50 * time.Millisecond)
	if len(ended) != 0 {
		t.Errorf("another terminal was ended: %s", <-ended)
	}
}

func TestIdleSignOut(t *testing.T) {
	now := time.Now()
	a := newApp("Administrator@vsphere.local")
	a.Store = tokens.New(func() time.Time { return now })
	a.IdleSignOut = time.Hour
	tb := a.Toolbox.(*fakeToolbox)
	h := a.Handler()
	call(t, h, "/api/signin", session, signinBody(password))
	ended := make(chan string, 1)
	a.Store.Track("Administrator@vsphere.local", func(why string) { ended <- why })
	now = now.Add(50 * time.Minute)
	a.Store.Touch("Administrator@vsphere.local") // typed
	now = now.Add(50 * time.Minute)
	a.SignOutIdle(context.Background())
	if _, ok := a.Store.Get("Administrator@vsphere.local"); !ok || len(tb.wiped) != 0 {
		t.Fatal("signed out within an hour of typing")
	}
	now = now.Add(11 * time.Minute)
	a.SignOutIdle(context.Background())
	if _, ok := a.Store.Get("Administrator@vsphere.local"); ok {
		t.Error("still signed in after an idle hour")
	}
	if why := <-ended; len(tb.wiped) != 1 || !strings.Contains(why, "without use") {
		t.Errorf("wiped %v, ended: %s", tb.wiped, why)
	}
}

func TestWipeOrphans(t *testing.T) {
	a := newApp("Administrator@vsphere.local")
	tb := a.Toolbox.(*fakeToolbox)
	tb.users = []string{"Administrator@vsphere.local", "gone@vsphere.local"}
	call(t, a.Handler(), "/api/signin", session, signinBody(password))
	a.WipeOrphans(context.Background())
	if len(tb.wiped) != 1 || tb.wiped[0] != "gone@vsphere.local" {
		t.Errorf("wiped %v: only the pods of users who are not signed in", tb.wiped)
	}
}

// TestRetryWipes: a wipe that fails at sign-out, or after a pod list that failed, is tried again
// until it works, a minute later and then less and less often; one whose user signed in again and
// whose pod has the new sign-in's tokens is dropped (V02).
func TestRetryWipes(t *testing.T) {
	a := newApp("Administrator@vsphere.local")
	tb := a.Toolbox.(*fakeToolbox)
	h := a.Handler()
	user := "Administrator@vsphere.local"
	call(t, h, "/api/signin", session, signinBody(password))
	tb.wipeErr = errors.New("the pod's host is not answering")
	if code, _ := call(t, h, "/api/signout", session, ""); code != http.StatusBadGateway {
		t.Fatalf("sign-out with a failed wipe: %d", code)
	}
	if p := a.PendingWipes(); len(p) != 1 || p[0] != user {
		t.Fatalf("pending wipes %v", p)
	}
	now := time.Now()
	a.RetryWipes(context.Background(), now) // not yet due
	if len(tb.wiped) != 1 {
		t.Fatalf("wiped %v before the retry was due", tb.wiped)
	}
	a.RetryWipes(context.Background(), now.Add(time.Minute)) // fails again: next in two minutes
	a.RetryWipes(context.Background(), now.Add(2*time.Minute))
	if len(tb.wiped) != 2 {
		t.Fatalf("wiped %v: the second retry came before its wait", tb.wiped)
	}
	tb.wipeErr = nil
	a.RetryWipes(context.Background(), now.Add(3*time.Minute))
	if len(tb.wiped) != 3 || len(a.PendingWipes()) != 0 {
		t.Fatalf("wiped %v, pending %v", tb.wiped, a.PendingWipes())
	}

	// The user signs in again and a terminal sets the pod up before the retry: it is dropped, and
	// the new tokens stay.
	tb.wipeErr = errors.New("not answering")
	call(t, h, "/api/signout", session, "")
	tb.wipeErr = nil
	call(t, h, "/api/signin", session, signinBody(password))
	tok, _ := a.Store.Get(user)
	if err := a.setup(context.Background(), user, tok, toolbox.PodInfo{Name: "p", UID: "u"}, nil, toolbox.Access{}, true); err != nil {
		t.Fatal(err)
	}
	wiped := len(tb.wiped)
	a.RetryWipes(context.Background(), time.Now().Add(time.Hour))
	if len(tb.wiped) != wiped || len(a.PendingWipes()) != 0 {
		t.Errorf("wiped the new sign-in's pod: %v, pending %v", tb.wiped, a.PendingWipes())
	}
	if _, ok := a.Store.Get(user); !ok {
		t.Error("the retry signed the user out")
	}
}

// TestWipeOrphansListFails: when the pods cannot be listed at start, WipeOrphans says so (Run
// tries again a minute later), and a pod it cannot wipe is left for RetryWipes.
func TestWipeOrphansListFails(t *testing.T) {
	a := newApp("Administrator@vsphere.local")
	tb := a.Toolbox.(*fakeToolbox)
	tb.users, tb.usersErr = []string{"gone@vsphere.local"}, errors.New("the Supervisor is not answering")
	if a.WipeOrphans(context.Background()) || len(tb.wiped) != 0 {
		t.Fatalf("listed: wiped %v", tb.wiped)
	}
	tb.usersErr, tb.wipeErr = nil, errors.New("not answering")
	if !a.WipeOrphans(context.Background()) {
		t.Fatal("not listed")
	}
	if p := a.PendingWipes(); len(p) != 1 || p[0] != "gone@vsphere.local" {
		t.Errorf("pending wipes %v", p)
	}
}

// TestExpiredSignOut: once a sign-in runs out, the user is signed out even while typing and with
// idle sign-out off: their terminals end and their pod is wiped (V05).
func TestExpiredSignOut(t *testing.T) {
	now := time.Now()
	a := newApp("Administrator@vsphere.local")
	a.Store = tokens.New(func() time.Time { return now })
	a.IdleSignOut = 0
	tb := a.Toolbox.(*fakeToolbox)
	h := a.Handler()
	call(t, h, "/api/signin", session, signinBody(password)) // valid for 10 hours
	ended := make(chan string, 1)
	a.Store.Track("Administrator@vsphere.local", func(why string) { ended <- why })
	now = now.Add(9 * time.Hour)
	a.Store.Touch("Administrator@vsphere.local")
	a.SignOutExpired(context.Background())
	if len(tb.wiped) != 0 {
		t.Fatal("signed out an hour before expiry")
	}
	now = now.Add(time.Hour)
	a.Store.Touch("Administrator@vsphere.local") // still typing
	a.SignOutExpired(context.Background())
	if why := <-ended; len(tb.wiped) != 1 || !strings.Contains(why, "expired") {
		t.Errorf("wiped %v, ended: %s", tb.wiped, why)
	}
	if len(a.Store.Expired()) != 0 {
		t.Error("still listed as expired after the sign-out")
	}
}
