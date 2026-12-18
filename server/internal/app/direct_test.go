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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/tokens"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/wcp"
)

const viewPassword = "view-password"

// directWorld is a Supervisor for the direct sign-in tests: who may sign in, the vSphere
// Namespaces it lists for each user, and what it answers when a user lists a vSphere Namespace's
// clusters (200 unless set: 403, or 500 for "cannot be read").
type directWorld struct {
	mu         sync.Mutex
	namespaces map[string][]string // by token
	listErr    error               // fails /wcp/workloads
	clusters   map[string]int      // by "token ns": the HTTP status
	logins     []string            // the user names the Supervisor was asked about
}

func (d *directWorld) Login(_ context.Context, user string, pw []byte) (wcp.Token, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.logins = append(d.logins, user)
	if user == "Administrator@vsphere.local" && string(pw) == password {
		return wcp.Token{Value: "sv-token-xyz", Subject: user, Expires: time.Now().Add(10 * time.Hour)}, nil
	}
	if string(pw) != viewPassword {
		return wcp.Token{}, wcp.ErrUnauthorized
	}
	switch strings.ToLower(user) {
	case "view@vsphere.local", "view":
		return wcp.Token{Value: "view-token", Subject: "view@vsphere.local", Expires: time.Now().Add(10 * time.Hour)}, nil
	case "nobody@vsphere.local":
		return wcp.Token{Value: "nobody-token", Subject: "nobody@vsphere.local", Expires: time.Now().Add(10 * time.Hour)}, nil
	}
	return wcp.Token{}, wcp.ErrUnauthorized
}

func (*directWorld) Cluster(context.Context, wcp.Token, string, string) (wcp.Cluster, error) {
	return wcp.Cluster{}, nil
}

func (d *directWorld) Namespaces(_ context.Context, t wcp.Token) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.namespaces[t.Value], d.listErr
}

func (d *directWorld) set(token, ns string, status int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.clusters[token+" "+ns] = status
}

func (d *directWorld) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) != 6 || parts[1] != "cluster.x-k8s.io" || parts[5] != "clusters" {
		http.Error(w, `{"kind":"Status","code":404}`, http.StatusNotFound)
		return
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	d.mu.Lock()
	status := d.clusters[token+" "+parts[4]]
	d.mu.Unlock()
	if status == 0 {
		// As the Supervisor: a user with no role in a namespace may not list its clusters.
		status = http.StatusForbidden
	}
	if status != http.StatusOK {
		http.Error(w, `{"kind":"Status","code":0}`, status)
		return
	}
	w.Write([]byte(`{"items":[]}`))
}

func newDirectApp(t *testing.T) (*App, *directWorld) {
	t.Helper()
	d := &directWorld{
		namespaces: map[string][]string{"view-token": {"team-a", "team-b", "svc-x"}, "nobody-token": nil},
		clusters:   map[string]int{"view-token team-a": 200, "view-token team-b": 200},
	}
	srv := httptest.NewTLSServer(d)
	t.Cleanup(srv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	k, err := kube.New(srv.URL, ca, func() (string, error) { return "sa", nil })
	if err != nil {
		t.Fatal(err)
	}
	a := newApp("Administrator@vsphere.local")
	a.WCP, a.Kube, a.DirectAddress = d, k, "terminal.example.com"
	return a, d
}

// direct calls the API with a direct session's id, if one is given.
func direct(t *testing.T, h http.Handler, path, id, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	if id != "" {
		req.Header.Set(DirectHeader, id)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func directBody(user, pw string) string {
	b, _ := json.Marshal(map[string]string{"user": user, "password": base64.StdEncoding.EncodeToString([]byte(pw))})
	return string(b)
}

// TestDirectSignInFlow: a user of a vSphere Namespace signs in with a user name and password, and
// the session in the answer stands for them from then on, until they sign out.
func TestDirectSignInFlow(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	a, d := newDirectApp(t)
	h := a.Handler()

	if code, out := direct(t, h, "/api/session", "", ""); code != 401 || out["code"] != "direct" {
		t.Errorf("no session: %d %v", code, out)
	}
	if code, out := direct(t, h, "/api/session", "made-up", ""); code != 401 || out["code"] != "direct" {
		t.Errorf("a made-up session: %d %v", code, out)
	}
	if code, out := direct(t, h, "/api/direct/signin", "", directBody("view@vsphere.local", "wrong")); code != 401 || out["code"] != "direct" {
		t.Errorf("wrong password: %d %v", code, out)
	}
	code, out := direct(t, h, "/api/direct/signin", "", directBody(" View ", viewPassword))
	id, _ := out["session"].(string)
	if code != 200 || out["signedIn"] != true || out["user"] != "view@vsphere.local" || len(id) < 40 {
		t.Fatalf("sign-in: %d %v", code, out)
	}
	if got := a.Store.Reach("view@vsphere.local"); strings.Join(got, ",") != "team-a,team-b" {
		t.Errorf("reach %v", got)
	}
	if code, out := direct(t, h, "/api/session", id, ""); code != 200 || out["user"] != "view@vsphere.local" || out["signedIn"] != true || out["session"] != nil {
		t.Errorf("session: %d %v", code, out)
	}
	if code, out := direct(t, h, "/api/ticket", id, ""); code != 200 || len(out["ticket"].(string)) < 40 {
		t.Errorf("ticket: %d %v", code, out)
	}
	// The vSphere Client's way in is as it was.
	if code, out := call(t, h, "/api/session", session, ""); code != 200 || out["user"] != "Administrator@vsphere.local" {
		t.Errorf("a vSphere Client session: %d %v", code, out)
	}
	if code, out := direct(t, h, "/api/signout", id, ""); code != 200 || out["signedIn"] != false {
		t.Errorf("sign-out: %d %v", code, out)
	}
	if code, out := direct(t, h, "/api/session", id, ""); code != 401 || out["code"] != "direct" {
		t.Errorf("the session after sign-out: %d %v", code, out)
	}
	if got := a.Toolbox.(*fakeToolbox).removed; len(got) != 1 || got[0] != "view@vsphere.local" {
		t.Errorf("removed %v", got)
	}
	if strings.Join(d.logins, ",") != "view@vsphere.local,View" {
		t.Errorf("the Supervisor was asked about %q", d.logins)
	}
	for _, secret := range []string{viewPassword, "wrong", base64.StdEncoding.EncodeToString([]byte(viewPassword)), id, "view-token"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the log holds %q:\n%s", secret, logs.String())
		}
	}
}

// TestDirectSignInOff: without the setting there is no direct sign-in, and a call without a
// vSphere Client session is refused as before.
func TestDirectSignInOff(t *testing.T) {
	a, d := newDirectApp(t)
	a.DirectAddress = ""
	h := a.Handler()
	if code, out := direct(t, h, "/api/direct/signin", "", directBody("view@vsphere.local", viewPassword)); code != 404 || out["code"] != "session" {
		t.Errorf("sign-in: %d %v", code, out)
	}
	if len(d.logins) != 0 {
		t.Errorf("the Supervisor was asked about %q", d.logins)
	}
	if code, out := direct(t, h, "/api/session", "anything", ""); code != 401 || out["code"] != "session" {
		t.Errorf("session: %d %v", code, out)
	}
}

// TestDirectSignInNeedsAVSphereNamespace: the Supervisor signs in every SSO user, so what lets a
// user in is a vSphere Namespace whose clusters they may list. Without one there is no session and
// no token kept; an answer that could not be read is not a no, and is not a yes either.
func TestDirectSignInNeedsAVSphereNamespace(t *testing.T) {
	a, d := newDirectApp(t)
	h := a.Handler()
	code, out := direct(t, h, "/api/direct/signin", "", directBody("nobody@vsphere.local", viewPassword))
	if code != 403 || out["code"] != "access" || out["session"] != nil || !strings.Contains(out["error"].(string), "nobody@vsphere.local has no vSphere Namespace") {
		t.Errorf("no vSphere Namespace: %d %v", code, out)
	}
	if _, ok := a.Store.Get("nobody@vsphere.local"); ok {
		t.Error("a token was kept for a user who was refused")
	}
	// Listed, but the user may not list its clusters.
	d.set("view-token", "team-a", 403)
	d.set("view-token", "team-b", 403)
	if code, out := direct(t, h, "/api/direct/signin", "", directBody("view@vsphere.local", viewPassword)); code != 403 || out["code"] != "access" {
		t.Errorf("no vSphere Namespace with clusters to list: %d %v", code, out)
	}
	// Not readable: neither.
	d.set("view-token", "team-a", 500)
	if code, out := direct(t, h, "/api/direct/signin", "", directBody("view@vsphere.local", viewPassword)); code != 502 || out["session"] != nil {
		t.Errorf("unreadable: %d %v", code, out)
	}
	d.set("view-token", "team-a", 200)
	d.listErr = errors.New("timeout")
	if code, out := direct(t, h, "/api/direct/signin", "", directBody("view@vsphere.local", viewPassword)); code != 502 || out["session"] != nil {
		t.Errorf("the list unreadable: %d %v", code, out)
	}
	// One is enough, even if another could not be read.
	d.listErr = nil
	d.set("view-token", "team-b", 500)
	if code, out := direct(t, h, "/api/direct/signin", "", directBody("view@vsphere.local", viewPassword)); code != 200 || out["session"] == nil {
		t.Errorf("one vSphere Namespace: %d %v", code, out)
	}
	if got := a.Store.Reach("view@vsphere.local"); strings.Join(got, ",") != "team-a" {
		t.Errorf("reach %v", got)
	}
}

// TestDirectSignInRefusesWhatIsNotAUserName: a colon would end the user name early where the
// Supervisor reads it, and the rest would be taken for the password.
func TestDirectSignInRefusesWhatIsNotAUserName(t *testing.T) {
	a, d := newDirectApp(t)
	h := a.Handler()
	for _, user := range []string{"", "  ", "view@vsphere.local:x", "view\n@vsphere.local", strings.Repeat("a", 257)} {
		if code, out := direct(t, h, "/api/direct/signin", "", directBody(user, viewPassword)); code != 400 || out["code"] != "direct" {
			t.Errorf("%q: %d %v", user, code, out)
		}
	}
	if code, _ := direct(t, h, "/api/direct/signin", "", `{"user":"view@vsphere.local"}`); code != 400 {
		t.Errorf("no password: %d", code)
	}
	if code, _ := direct(t, h, "/api/direct/signin", "", `not JSON`); code != 400 {
		t.Errorf("not JSON: %d", code)
	}
	if len(d.logins) != 0 {
		t.Errorf("the Supervisor was asked about %q", d.logins)
	}
}

// TestDirectSignInLimitsFailures: five failures in five minutes lock that user name's sign-in.
func TestDirectSignInLimitsFailures(t *testing.T) {
	a, _ := newDirectApp(t)
	h := a.Handler()
	for i := range tokens.FailedLimit {
		if code, _ := direct(t, h, "/api/direct/signin", "", directBody("view@vsphere.local", "wrong")); code != 401 {
			t.Fatalf("failure %d: %d", i, code)
		}
	}
	if code, _ := direct(t, h, "/api/direct/signin", "", directBody("VIEW@vsphere.local", viewPassword)); code != 429 {
		t.Errorf("after the limit: %d", code)
	}
	// The vSphere Client's sign-in of a user of that name is counted apart: nobody who can only
	// reach the direct page locks a vSphere administrator out of theirs.
	if done, ok := a.Store.Attempt("view@vsphere.local"); !ok {
		t.Error("the vSphere Client's sign-in for that name is locked too")
	} else {
		done(false)
	}
}

// TestDirectTriesForgetNames: a name with no failure left is forgotten, the limit holds however the
// name is spelled, and made-up names cannot pile up without end.
func TestDirectTriesForgetNames(t *testing.T) {
	var tr tries
	now := time.Now()
	for i := range tokens.FailedLimit {
		done, ok := tr.start("view@vsphere.local", now)
		if !ok {
			t.Fatalf("try %d refused", i)
		}
		done(true)
	}
	if _, ok := tr.start("view@vsphere.local", now); ok {
		t.Error("a try past the limit was allowed")
	}
	done, ok := tr.start("other@vsphere.local", now)
	if !ok {
		t.Fatal("another name was refused")
	}
	done(false)
	if len(tr.failed) != 1 || len(tr.trying) != 0 {
		t.Errorf("kept %d names with failures and %d under way", len(tr.failed), len(tr.trying))
	}
	if done, ok := tr.start("view@vsphere.local", now.Add(tokens.FailedWindow+time.Second)); !ok {
		t.Error("refused after the window")
	} else {
		done(false)
	}
	if len(tr.failed) != 0 {
		t.Errorf("kept %d names after the window", len(tr.failed))
	}
	var open []func(bool)
	for i := range MaxDirectNames {
		done, ok := tr.start(fmt.Sprint("made-up-", i), now)
		if !ok {
			t.Fatalf("name %d refused", i)
		}
		open = append(open, done)
	}
	if _, ok := tr.start("one-more", now); ok {
		t.Error("a name past the cap was allowed")
	}
	for _, done := range open {
		done(false)
	}
	if _, ok := tr.start("one-more", now); !ok {
		t.Error("refused after the others ended")
	}
}

// TestCheckDirectSignsOutWhoLostAVSphereNamespace: the check each minute signs out a user the
// Supervisor now refuses in a vSphere Namespace they had, which deletes their toolbox pod. What
// cannot be read signs nobody out, and a vSphere Namespace gained is one they have from then on.
func TestCheckDirectSignsOutWhoLostAVSphereNamespace(t *testing.T) {
	a, d := newDirectApp(t)
	h := a.Handler()
	tb := a.Toolbox.(*fakeToolbox)
	_, out := direct(t, h, "/api/direct/signin", "", directBody("view@vsphere.local", viewPassword))
	id := out["session"].(string)
	// The vSphere Client's users are not checked this way.
	call(t, h, "/api/signin", session, signinBody(password))
	ctx := context.Background()

	a.CheckDirect(ctx)
	if code, _ := direct(t, h, "/api/session", id, ""); code != 200 || len(tb.removed) != 0 {
		t.Fatalf("nothing changed: %d, removed %v", code, tb.removed)
	}
	// Unreadable: still signed in.
	d.set("view-token", "team-a", 500)
	d.listErr = errors.New("timeout")
	a.CheckDirect(ctx)
	if code, _ := direct(t, h, "/api/session", id, ""); code != 200 || len(tb.removed) != 0 {
		t.Fatalf("unreadable: %d, removed %v", code, tb.removed)
	}
	if got := a.Store.Reach("view@vsphere.local"); strings.Join(got, ",") != "team-a,team-b" {
		t.Errorf("reach after an unreadable check: %v", got)
	}
	// One gained.
	d.listErr = nil
	d.set("view-token", "team-a", 200)
	d.mu.Lock()
	d.namespaces["view-token"] = []string{"team-a", "team-b", "team-c"}
	d.mu.Unlock()
	d.set("view-token", "team-c", 200)
	a.CheckDirect(ctx)
	if got := a.Store.Reach("view@vsphere.local"); strings.Join(got, ",") != "team-a,team-b,team-c" {
		t.Errorf("reach after gaining one: %v", got)
	}
	// One lost: the Supervisor no longer lists it, and refuses its clusters.
	var said string
	untrack := a.Store.Track("view@vsphere.local", func(why string) { said = why })
	defer untrack()
	d.mu.Lock()
	d.namespaces["view-token"] = []string{"team-a", "team-c"}
	d.mu.Unlock()
	d.set("view-token", "team-b", 403)
	a.CheckDirect(ctx)
	if code, out := direct(t, h, "/api/session", id, ""); code != 401 || out["code"] != "direct" {
		t.Errorf("after losing one: %d %v", code, out)
	}
	if len(tb.removed) != 1 || tb.removed[0] != "view@vsphere.local" {
		t.Errorf("removed %v", tb.removed)
	}
	for range 100 {
		if said != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(said, "Your access to vSphere Namespace team-b has ended") {
		t.Errorf("the open terminal was told %q", said)
	}
	if code, out := call(t, h, "/api/session", session, ""); code != 200 || out["signedIn"] != true {
		t.Errorf("the vSphere Client's user: %d %v", code, out)
	}
}

// TestDirectSessionsEndOldestFirst: a user has at most MaxSessions sessions.
func TestDirectSessionsEndOldestFirst(t *testing.T) {
	a, _ := newDirectApp(t)
	h := a.Handler()
	var ids []string
	for range tokens.MaxSessions + 1 {
		_, out := direct(t, h, "/api/direct/signin", "", directBody("view@vsphere.local", viewPassword))
		ids = append(ids, out["session"].(string))
	}
	if code, _ := direct(t, h, "/api/session", ids[0], ""); code != 401 {
		t.Errorf("the oldest session: %d", code)
	}
	if code, _ := direct(t, h, "/api/session", ids[1], ""); code != 200 {
		t.Errorf("the second session: %d", code)
	}
	if code, _ := direct(t, h, "/api/session", ids[len(ids)-1], ""); code != 200 {
		t.Errorf("the newest session: %d", code)
	}
}
