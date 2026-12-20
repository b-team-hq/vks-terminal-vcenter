// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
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

// fakeToolbox records whose pods were removed; removeErr fails the removal. users are the owners
// of its pods.
type fakeToolbox struct {
	removed   []string
	removeErr error
	users     []string
	// usersErr fails listing the pods.
	usersErr error
	// writing, if set, is called while a setup writes into the pod.
	writing func()
	// removing, if set, is called while a user's pod is being removed.
	removing func(user string)
	// uploaded: each upload's user, header and body; answer and uploadErr: what Upload returns
	// (default Done, with the file saved).
	uploaded  []fakeUpload
	answer    *toolbox.UploadAnswer
	uploadErr error
}

type fakeUpload struct {
	user   string
	header toolbox.UploadHeader
	body   string
}

func (f *fakeToolbox) Upload(_ context.Context, user string, h toolbox.UploadHeader, body io.Reader) (toolbox.UploadAnswer, error) {
	b, _ := io.ReadAll(body)
	f.uploaded = append(f.uploaded, fakeUpload{user, h, string(b)})
	if f.answer != nil || f.uploadErr != nil {
		return *cmp.Or(f.answer, &toolbox.UploadAnswer{}), f.uploadErr
	}
	return toolbox.UploadAnswer{Done: true, Saved: []string{h.Files[0].Name}}, nil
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
func (*fakeToolbox) Shell(context.Context, string, toolbox.PodInfo, int, int) (*websocket.Conn, error) {
	return nil, errors.New("no pods in this test")
}
func (f *fakeToolbox) Remove(_ context.Context, user string) error {
	f.removed = append(f.removed, user)
	if f.removing != nil {
		f.removing(user)
	}
	if f.removeErr != nil {
		return f.removeErr
	}
	f.users = slices.DeleteFunc(f.users, func(u string) bool { return u == user })
	return nil
}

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

// TestSignOutRemovesThePod: signing out deletes the toolbox pod; a pod that cannot be deleted is
// reported with the code "pending", says whether it may still hold the tokens, and the user is
// signed out all the same.
func TestSignOutRemovesThePod(t *testing.T) {
	a := newApp("Administrator@vsphere.local")
	tb := a.Toolbox.(*fakeToolbox)
	h := a.Handler()
	call(t, h, "/api/signin", session, signinBody(password))
	if code, out := call(t, h, "/api/signout", session, ""); code != 200 || out["signedIn"] != false {
		t.Errorf("sign-out: %d %v", code, out)
	}
	if len(tb.removed) != 1 || tb.removed[0] != "Administrator@vsphere.local" {
		t.Errorf("removed %v", tb.removed)
	}
	// Not deleted, but wiped: the answer does not say it holds the tokens.
	call(t, h, "/api/signin", session, signinBody(password))
	tb.removeErr = &toolbox.RemoveError{Err: errors.New("deleting pod p: forbidden"), Wiped: true}
	code, out := call(t, h, "/api/signout", session, "")
	if msg, _ := out["error"].(string); code != 502 || out["code"] != "pending" || !strings.Contains(msg, "could not be deleted yet") ||
		strings.Contains(msg, "may still hold your tokens") {
		t.Errorf("failed deletion: %d %v", code, out)
	}
	// Neither deleted nor wiped: it says so.
	call(t, h, "/api/signin", session, signinBody(password))
	tb.removeErr = &toolbox.RemoveError{Err: errors.New("pod p cannot be reached")}
	if code, out := call(t, h, "/api/signout", session, ""); code != 502 || out["code"] != "pending" ||
		!strings.Contains(out["error"].(string), "may still hold your tokens") {
		t.Errorf("failed deletion and wipe: %d %v", code, out)
	}
	if code, out := call(t, h, "/api/session", session, ""); code != 200 || out["signedIn"] != false {
		t.Errorf("still signed in after a failed deletion: %d %v", code, out)
	}
	// Trying again, signed out already, removes the pod.
	tb.removeErr = nil
	if code, _ := call(t, h, "/api/signout", session, ""); code != 200 || tb.removed[len(tb.removed)-1] != "Administrator@vsphere.local" {
		t.Errorf("trying again: %d, removed %v", code, tb.removed)
	}
	// There is no longer a way to delete the pod and stay signed in.
	if code, _ := call(t, h, "/api/toolbox/delete", session, ""); code == 200 {
		t.Error("/api/toolbox/delete still answers")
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
// it, then removes the pod once, and the server keeps nothing of the setup (V01).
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
	if len(tb.removed) != 1 {
		t.Errorf("removed %v, want once", tb.removed)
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
	// A setup under way holds the pod: the sign-out's removal comes after it.
	unlock := a.Store.LockPod("Administrator@vsphere.local")
	done := make(chan struct{})
	go func() {
		call(t, h, "/api/signout", session, "")
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	if len(tb.removed) != 0 {
		t.Error("removed while a setup held the pod")
	}
	unlock()
	<-done
	if len(tb.removed) != 1 {
		t.Errorf("removed %v", tb.removed)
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
	if _, ok := a.Store.Get("Administrator@vsphere.local"); !ok || len(tb.removed) != 0 {
		t.Fatal("signed out within an hour of typing")
	}
	now = now.Add(11 * time.Minute)
	a.SignOutIdle(context.Background())
	if _, ok := a.Store.Get("Administrator@vsphere.local"); ok {
		t.Error("still signed in after an idle hour")
	}
	if why := <-ended; len(tb.removed) != 1 || !strings.Contains(why, "without use") {
		t.Errorf("removed %v, ended: %s", tb.removed, why)
	}
}

// TestRemoveOrphans: the pods of users who are not signed in are removed (all of them after a
// restart); a removal that fails, or a list that fails, is tried again on the next run, and stops
// once the user has signed in again.
func TestRemoveOrphans(t *testing.T) {
	a := newApp("Administrator@vsphere.local")
	tb := a.Toolbox.(*fakeToolbox)
	tb.users = []string{"Administrator@vsphere.local", "gone@vsphere.local"}
	call(t, a.Handler(), "/api/signin", session, signinBody(password))
	if !a.RemoveOrphans(context.Background()) {
		t.Fatal("not listed")
	}
	if len(tb.removed) != 1 || tb.removed[0] != "gone@vsphere.local" {
		t.Errorf("removed %v: only the pods of users who are not signed in", tb.removed)
	}
	a.RemoveOrphans(context.Background())
	if len(tb.removed) != 1 {
		t.Errorf("removed %v: a pod that is gone was removed again", tb.removed)
	}
}

// TestRemoveOrphansRetries: a pod that could not be deleted at sign-out is tried again on each
// run until it goes; a failed list is tried again too. A user who signed in again keeps their pod.
func TestRemoveOrphansRetries(t *testing.T) {
	a := newApp("Administrator@vsphere.local")
	tb := a.Toolbox.(*fakeToolbox)
	h := a.Handler()
	user := "Administrator@vsphere.local"
	tb.users = []string{user}
	call(t, h, "/api/signin", session, signinBody(password))
	tb.removeErr = &toolbox.RemoveError{Err: errors.New("the pod's host is not answering")}
	if code, _ := call(t, h, "/api/signout", session, ""); code != http.StatusBadGateway {
		t.Fatalf("sign-out with a failed deletion: %d", code)
	}
	tb.usersErr = errors.New("the Supervisor is not answering")
	if a.RemoveOrphans(context.Background()) || len(tb.removed) != 1 {
		t.Fatalf("listed: removed %v", tb.removed)
	}
	tb.usersErr = nil
	a.RemoveOrphans(context.Background()) // fails again
	tb.removeErr = nil
	a.RemoveOrphans(context.Background())
	if len(tb.removed) != 3 || len(tb.users) != 0 {
		t.Fatalf("removed %v, pods of %v", tb.removed, tb.users)
	}

	// The deletion fails, then the user signs in again before the next run: their pod is theirs.
	tb.users = []string{user}
	tb.removeErr = &toolbox.RemoveError{Err: errors.New("not answering")}
	call(t, h, "/api/signout", session, "")
	tb.removeErr = nil
	call(t, h, "/api/signin", session, signinBody(password))
	removed := len(tb.removed)
	a.RemoveOrphans(context.Background())
	if len(tb.removed) != removed {
		t.Errorf("removed the pod of a user who signed in again: %v", tb.removed)
	}
	if _, ok := a.Store.Get(user); !ok {
		t.Error("the retry signed the user out")
	}
}

// TestSignOutRetry: trying a failed deletion again deletes the pod it left, and nothing of a user who
// has signed in again since.
func TestSignOutRetry(t *testing.T) {
	a := newApp("Administrator@vsphere.local")
	tb := a.Toolbox.(*fakeToolbox)
	h := a.Handler()
	user := "Administrator@vsphere.local"
	const retry = `{"retry":true}`
	call(t, h, "/api/signin", session, signinBody(password))
	tb.removeErr = &toolbox.RemoveError{Err: errors.New("not answering")}
	if code, out := call(t, h, "/api/signout", session, ""); code != 502 || out["code"] != "pending" {
		t.Fatalf("sign-out with a failed deletion: %d %v", code, out)
	}
	if code, out := call(t, h, "/api/signout", session, retry); code != 502 || out["code"] != "pending" {
		t.Errorf("a retry that fails: %d %v", code, out)
	}
	tb.removeErr = nil
	if code, out := call(t, h, "/api/signout", session, retry); code != 200 || out["signedIn"] != false || len(tb.removed) != 3 {
		t.Errorf("a retry that works: %d %v, removed %v", code, out, tb.removed)
	}
	call(t, h, "/api/signin", session, signinBody(password))
	if code, out := call(t, h, "/api/signout", session, retry); code != 409 || out["code"] != "signedin" || len(tb.removed) != 3 {
		t.Errorf("a retry after a new sign-in: %d %v, removed %v", code, out, tb.removed)
	}
	if _, ok := a.Store.Get(user); !ok {
		t.Error("the retry signed the user out")
	}
	if code, _ := call(t, h, "/api/signout", session, "{"); code != 400 || len(tb.removed) != 3 {
		t.Errorf("a body that cannot be read: %d, removed %v", code, tb.removed)
	}
	if code, _ := call(t, h, "/api/signout", session, "{}"); code != 200 || len(tb.removed) != 4 {
		t.Errorf("a sign-out: %d, removed %v", code, tb.removed)
	}
}

// TestExpiredSignOut: once a sign-in runs out, the user is signed out even while typing and with
// idle sign-out off: their terminals end and their pod is removed (V05).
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
	if len(tb.removed) != 0 {
		t.Fatal("signed out an hour before expiry")
	}
	now = now.Add(time.Hour)
	a.Store.Touch("Administrator@vsphere.local") // still typing
	a.SignOutExpired(context.Background())
	if why := <-ended; len(tb.removed) != 1 || !strings.Contains(why, "expired") {
		t.Errorf("removed %v, ended: %s", tb.removed, why)
	}
	if len(a.Store.Expired()) != 0 {
		t.Error("still listed as expired after the sign-out")
	}
}

// TestSignOutChecksAgain: deleting one user's pod takes time. A user who was due too, and who comes
// back meanwhile, keeps their sign-in, terminals and pod.
func TestSignOutChecksAgain(t *testing.T) {
	const one, two = "one@vsphere.local", "two@vsphere.local"
	for name, c := range map[string]struct {
		after    time.Duration // when both are due
		signOut  func(*App, context.Context)
		comeBack func(a *App, user string, now time.Time)
	}{
		"idle, then typing": {time.Hour, (*App).SignOutIdle, func(a *App, user string, _ time.Time) { a.Store.Touch(user) }},
		"idle, then signed in again": {time.Hour, (*App).SignOutIdle, func(a *App, user string, now time.Time) {
			a.Store.Put(user, wcp.Token{Value: "new", Expires: now.Add(10 * time.Hour)})
		}},
		"expired, then signed in again": {10 * time.Hour, (*App).SignOutExpired, func(a *App, user string, now time.Time) {
			a.Store.Put(user, wcp.Token{Value: "new", Expires: now.Add(10 * time.Hour)})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			now := time.Now()
			a := newApp("")
			a.Store = tokens.New(func() time.Time { return now })
			a.IdleSignOut = time.Hour
			tb := a.Toolbox.(*fakeToolbox)
			ended := make(chan string, 2)
			for _, user := range []string{one, two} {
				a.Store.Put(user, wcp.Token{Value: "old", Expires: now.Add(10 * time.Hour)})
				a.Store.Track(user, func(string) { ended <- user })
			}
			now = now.Add(c.after)
			back := ""
			tb.removing = func(user string) {
				if back == "" { // the first pod is being deleted: the other user, still to come, is back
					back = map[string]string{one: two, two: one}[user]
					c.comeBack(a, back, now)
				}
			}
			c.signOut(a, context.Background())
			if len(tb.removed) != 1 || tb.removed[0] == back {
				t.Errorf("%s came back: removed the pods of %v", back, tb.removed)
			}
			if _, ok := a.Store.Get(back); !ok {
				t.Errorf("%s came back, and was signed out", back)
			}
			if user := <-ended; user == back {
				t.Errorf("%s came back, and their terminal was ended", back)
			}
		})
	}
}

// TestUpload: an upload goes to the signed-in user's own toolbox, the one vCenter names, with the
// name, folder and length the request gives; the pod's refusals come back with their codes, and
// the log records every upload without the user's credentials.
func TestUpload(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	a := newApp("Administrator@vsphere.local")
	tb := a.Toolbox.(*fakeToolbox)
	h := a.Handler()
	if code, out := call(t, h, "/api/upload?name=a.txt", session, "hello"); code != 401 || out["code"] != "signin" {
		t.Errorf("before sign-in: %d %v", code, out)
	}
	if code, _ := call(t, h, "/api/upload?name=a.txt", "", "hello"); code != 401 {
		t.Errorf("without a session: %d", code)
	}
	call(t, h, "/api/signin", session, signinBody(password))
	code, out := call(t, h, "/api/upload?name=a.txt&dir=notes&user=someone-else", session, "hello")
	if code != 200 || out["done"] != true {
		t.Fatalf("upload: %d %v", code, out)
	}
	want := fakeUpload{"Administrator@vsphere.local", toolbox.UploadHeader{Dir: "notes",
		Files: []toolbox.UploadFile{{Name: "a.txt", Size: 5}}}, "hello"}
	if len(tb.uploaded) != 1 || !reflect.DeepEqual(tb.uploaded[0], want) {
		t.Errorf("uploaded %+v, want %+v", tb.uploaded, want)
	}
	if !strings.Contains(logs.String(), "upload by Administrator@vsphere.local to toolbox-") ||
		!strings.Contains(logs.String(), "~/notes/a.txt, 5 bytes") || !strings.Contains(logs.String(), "saved a.txt") {
		t.Errorf("log:\n%s", logs.String())
	}
	if code, _ := call(t, h, "/api/upload?name=b.txt&replace=true", session, "x"); code != 200 || !tb.uploaded[1].header.Replace {
		t.Errorf("replace: %d %+v", code, tb.uploaded[1])
	}
	if code, out := call(t, h, "/api/upload", session, "x"); code != 400 {
		t.Errorf("no name: %d %v", code, out)
	}
	// A check sends the size it is given, and no body.
	if code, _ := call(t, h, "/api/upload?name=c.txt&check=true&size=123", session, ""); code != 200 ||
		!tb.uploaded[2].header.Check || tb.uploaded[2].header.Files[0].Size != 123 || tb.uploaded[2].body != "" {
		t.Errorf("check: %d %+v", code, tb.uploaded[2])
	}
	if code, _ := call(t, h, "/api/upload?name=c.txt&check=true", session, ""); code != 400 {
		t.Errorf("check without a size: %d", code)
	}
	for c, status := range map[string]int{"exists": 409, "space": 507, "name": 422, "toolbox": 409, "write": 502} {
		tb.answer = &toolbox.UploadAnswer{Error: "refused", Code: c, Exists: []string{"a.txt"}}
		if code, out := call(t, h, "/api/upload?name=a.txt", session, "x"); code != status || out["code"] != c || out["error"] != "refused" {
			t.Errorf("%s: %d %v", c, code, out)
		}
	}
	tb.answer, tb.uploadErr = nil, toolbox.ErrNoToolbox
	if code, out := call(t, h, "/api/upload?name=a.txt", session, "x"); code != 409 || out["code"] != "toolbox" {
		t.Errorf("no toolbox: %d %v", code, out)
	}
	for _, secret := range []string{password, session, "sv-token-xyz"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
}

// TestUploadOneAtATime: a user's second upload, while the first is under way, is refused.
func TestUploadOneAtATime(t *testing.T) {
	a := newApp("Administrator@vsphere.local")
	h := a.Handler()
	call(t, h, "/api/signin", session, signinBody(password))
	a.uploading.Store(strings.ToLower("Administrator@vsphere.local"), true)
	if code, _ := call(t, h, "/api/upload?name=a.txt", session, "x"); code != 429 {
		t.Errorf("second upload: %d", code)
	}
	a.uploading.Clear()
	if code, _ := call(t, h, "/api/upload?name=a.txt", session, "x"); code != 200 {
		t.Errorf("after the first: %d", code)
	}
}
