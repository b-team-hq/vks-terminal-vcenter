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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/testpki"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/toolbox"
	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/wcp"
)

const admin = "Administrator@vsphere.local"

// supervisor is a Supervisor with several control plane nodes. Its login service has a pod on each,
// which knows only the sign-ins that it took itself, and the load balancer before them sends each
// request to the next one. Its Kubernetes API takes the Supervisor token everywhere.
type supervisor struct {
	mu       sync.Mutex
	nodes    []map[string]bool // each login pod's sign-ins, by Supervisor token
	next     int
	issued   int
	bearers  int                 // requests to the login service with a token in place of the password
	clusters map[string][]string // by vSphere Namespace
	listErr  map[string]int      // the Kubernetes API's answer for a vSphere Namespace's clusters
	loginErr map[string]int      // the login service's answer for a cluster, by <namespace>/<name>
	nsErr    int                 // the login service's answer for the list of vSphere Namespaces
}

func (s *supervisor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ns, ok := strings.CutPrefix(r.URL.Path, "/apis/cluster.x-k8s.io/v1beta1/namespaces/"); ok {
		ns = strings.TrimSuffix(ns, "/clusters")
		if code := s.listErr[ns]; code != 0 {
			http.Error(w, `{"kind":"Status","message":"made up"}`, code)
			return
		}
		type meta struct {
			Name string `json:"name"`
		}
		items := []map[string]meta{}
		for _, c := range s.clusters[ns] {
			items = append(items, map[string]meta{"metadata": {c}})
		}
		json.NewEncoder(w).Encode(map[string]any{"items": items})
		return
	}
	pod := s.nodes[s.next%len(s.nodes)]
	s.next++
	user, pw, basic := r.BasicAuth()
	if !basic {
		s.bearers++
		if !pod[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] {
			http.Error(w, "could not login with signer", http.StatusInternalServerError)
			return
		}
	} else if user != admin || pw != password {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	if r.URL.Path == "/wcp/workloads" {
		if s.nsErr != 0 {
			http.Error(w, "made up", s.nsErr)
			return
		}
		list := []map[string]string{{"namespace": "svc-x"}}
		for ns := range s.clusters {
			list = append(list, map[string]string{"namespace": ns})
		}
		json.NewEncoder(w).Encode(list)
		return
	}
	var in struct {
		Name      string `json:"guest_cluster_name"`
		Namespace string `json:"guest_cluster_namespace"`
	}
	json.NewDecoder(r.Body).Decode(&in)
	s.issued++
	part := func(v any) string { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
	token := part(map[string]string{"alg": "none"}) + "." +
		part(map[string]any{"sub": admin, "exp": time.Now().Add(10 * time.Hour).Unix(), "for": in.Name, "n": s.issued}) + ".sig"
	if in.Name == "" {
		pod[token] = true
		json.NewEncoder(w).Encode(map[string]string{"session_id": token})
		return
	}
	if code := s.loginErr[in.Namespace+"/"+in.Name]; code != 0 {
		http.Error(w, "made up", code)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{
		"session_id": token, "guest_cluster_server": "192.0.2.20", "guest_cluster_ca": string(testpki.CA()),
	})
}

// onSupervisor is an App whose users sign in to s, for real.
func onSupervisor(t *testing.T, s *supervisor) *App {
	t.Helper()
	if s.nodes == nil {
		s.nodes = []map[string]bool{{}, {}, {}}
	}
	srv := httptest.NewTLSServer(s)
	t.Cleanup(srv.Close)
	a := newApp(admin)
	var err error
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if a.Kube, err = kube.New(srv.URL, ca, func() (string, error) { return "sa", nil }); err != nil {
		t.Fatal(err)
	}
	a.WCP = wcp.New(strings.TrimPrefix(srv.URL, "https://"), srv.Client())
	a.Endpoint, a.SignInAt = "192.0.2.10", "supervisor.example.com"
	return a
}

// gotClusters are the clusters an access has, each with its token if WITH is set.
func gotClusters(acc toolbox.Access, with bool) string {
	var out []string
	for _, c := range acc.Clusters {
		s := c.Namespace + "/" + c.Name
		if with {
			s += "=" + c.Token
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// TestSignInOnEveryNode: on a Supervisor with three control plane nodes, one sign-in gets a token
// for every cluster, whichever login pod each request reaches, and no request relies on a pod
// knowing the sign-in.
func TestSignInOnEveryNode(t *testing.T) {
	s := &supervisor{clusters: map[string][]string{"ns1": {"a", "b", "c"}, "ns2": {"d", "e"}, "ns3": nil}}
	a := onSupervisor(t, s)
	if code, out := call(t, a.Handler(), "/api/signin", session, signinBody(password)); code != http.StatusOK {
		t.Fatalf("sign-in: %d %v", code, out)
	}
	in, _ := a.Store.Get(admin)
	if got := gotClusters(in.Access, false); got != "ns1/a ns1/b ns1/c ns2/d ns2/e" || in.Missed.Text != "" {
		t.Errorf("clusters %q, missed %+v", got, in.Missed)
	}
	if got := strings.Join(in.Access.Namespaces, " "); got != "ns1 ns2 ns3" {
		t.Errorf("vSphere Namespaces %q", got)
	}
	seen := map[string]bool{in.Access.Supervisor.Token: true}
	for _, c := range in.Access.Clusters {
		if c.Token == "" || seen[c.Token] || c.Server != "https://192.0.2.20:6443" {
			t.Errorf("%s/%s has no token or address of its own", c.Namespace, c.Name)
		}
		seen[c.Token] = true
	}
	if s.bearers != 0 {
		t.Errorf("%d requests relied on a login pod knowing the sign-in", s.bearers)
	}
	// The made-up login service does forget: another pod does not know the sign-in.
	refused := 0
	for range s.nodes {
		req := httptest.NewRequest("GET", "/wcp/workloads", nil)
		req.Header.Set("Authorization", "Bearer "+in.Value)
		rec := httptest.NewRecorder()
		if s.ServeHTTP(rec, req); rec.Code == http.StatusInternalServerError {
			refused++
		}
	}
	if refused != 2 {
		t.Errorf("%d of 3 login pods refused the Supervisor token, want 2", refused)
	}
}

// TestSignInAgain: a user who signs in again keeps their toolbox, gets the clusters made since, and
// keeps what could not be read this time with the tokens of the earlier sign-in. Only an answer
// drops a context.
func TestSignInAgain(t *testing.T) {
	s := &supervisor{clusters: map[string][]string{"ns1": {"a", "b"}, "ns2": {"c"}, "ns3": {"d"}, "ns4": {"e"}}}
	a := onSupervisor(t, s)
	h := a.Handler()
	call(t, h, "/api/signin", session, signinBody(password))
	first, _ := a.Store.Get(admin)
	token := map[string]string{}
	for _, c := range first.Access.Clusters {
		token[c.Namespace+"/"+c.Name] = c.Token
	}
	s.clusters["ns1"] = []string{"a", "b", "new"}      // one more
	s.loginErr = map[string]int{"ns1/b": 500}          // b's token cannot be had
	s.listErr = map[string]int{"ns2": 503, "ns3": 403} // ns2 cannot be read, ns3 is closed to the user
	delete(s.clusters, "ns4")                          // gone
	if code, out := call(t, h, "/api/signin", session, signinBody(password)); code != http.StatusOK {
		t.Fatalf("sign-in: %d %v", code, out)
	}
	in, _ := a.Store.Get(admin)
	if got := gotClusters(in.Access, false); got != "ns1/a ns1/b ns1/new ns2/c" {
		t.Errorf("clusters %q", got)
	}
	for _, c := range in.Access.Clusters {
		name := c.Namespace + "/" + c.Name
		if keeps := name == "ns1/b" || name == "ns2/c"; keeps != (c.Token == token[name]) || c.Token == "" {
			t.Errorf("%s: has its earlier token: %v, want %v", name, c.Token == token[name], keeps)
		}
	}
	if in.Missed.Text != "1 cluster could not be signed in to again. The clusters in 1 vSphere Namespace could not be listed." ||
		!strings.Contains(strings.Join(in.Missed.Details, "\n"), "ns1/b: the Supervisor's /wcp/login answered HTTP 500 made up") {
		t.Errorf("missed %+v", in.Missed)
	}
	if tb := a.Toolbox.(*fakeToolbox); len(tb.removed) != 0 {
		t.Errorf("signing in again deleted the toolbox pods of %v", tb.removed)
	}
	// A wrong password changes nothing.
	if code, _ := call(t, h, "/api/signin", session, signinBody("wrong")); code != http.StatusUnauthorized {
		t.Errorf("wrong password: %d", code)
	}
	if still, ok := a.Store.Get(admin); !ok || still.Value != in.Value {
		t.Error("a wrong password ended or changed the sign-in")
	}
}

// TestMissed: what a sign-in could not get is said shortly, with the Supervisor's own answers and
// the documented way in behind it, and in the log. It blames no password and gives none away.
func TestMissed(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	s := &supervisor{clusters: map[string][]string{"ns1": {"a", "b"}, "ns2": {"c"}},
		loginErr: map[string]int{"ns1/b": 401, "ns2/c": 500}}
	a := onSupervisor(t, s)
	call(t, a.Handler(), "/api/signin", session, signinBody(password))
	in, ok := a.Store.Get(admin)
	if got := gotClusters(in.Access, false); !ok || got != "ns1/a" {
		t.Errorf("signed in %v, clusters %q", ok, got)
	}
	details := strings.Join(in.Missed.Details, "\n")
	if in.Missed.Text != "2 clusters could not be added." {
		t.Errorf("text %q", in.Missed.Text)
	}
	for _, want := range []string{
		"Your password was accepted",
		"ns1/b: the Supervisor's /wcp/login answered HTTP 401 made up",
		"ns2/c: the Supervisor's /wcp/login answered HTTP 500 made up",
		"vcf context create --endpoint supervisor.example.com --username " + admin + " --workload-cluster-name b --workload-cluster-namespace ns1",
	} {
		if !strings.Contains(details, want) {
			t.Errorf("the details lack %q:\n%s", want, details)
		}
	}
	if strings.Contains(details, "refused the user name") {
		t.Errorf("the details blame the password:\n%s", details)
	}
	if out := logs.String(); !strings.Contains(out, "ns2/c: the Supervisor's /wcp/login answered HTTP 500 made up") ||
		!strings.Contains(out, "2 vSphere Namespaces, 1 of 3 clusters") {
		t.Errorf("log:\n%s", out)
	}
	for _, secret := range []string{password, base64.StdEncoding.EncodeToString([]byte(admin + ":" + password)), in.Value, in.Access.Clusters[0].Token} {
		if strings.Contains(logs.String()+details+in.Missed.Text, secret) {
			t.Error("a secret is in the log or in what the user is told")
		}
	}

	// The vSphere Namespaces cannot be listed: signed in all the same, and what there was is kept.
	s.nsErr = http.StatusBadGateway
	if code, _ := call(t, a.Handler(), "/api/signin", session, signinBody(password)); code != http.StatusOK {
		t.Errorf("sign-in: %d", code)
	}
	again, _ := a.Store.Get(admin)
	if got := gotClusters(again.Access, false); got != "ns1/a" || again.Value == in.Value ||
		again.Missed.Text != "Your vSphere Namespaces and clusters could not be listed." {
		t.Errorf("clusters %q, missed %+v", got, again.Missed)
	}
}

// vcenterNamespaces is a vCenter that lists vSphere Namespaces.
type vcenterNamespaces struct {
	fakeIdentity
	names []string
	err   error
	asked *[]string
}

func (v vcenterNamespaces) Namespaces(_ context.Context, token, supervisor string) ([]string, error) {
	*v.asked = append(*v.asked, token+" "+supervisor)
	return v.names, v.err
}

// TestNamespacesFromVCenter: vCenter's list is used if it gives one, else the Supervisor's.
func TestNamespacesFromVCenter(t *testing.T) {
	for name, c := range map[string]struct {
		names []string
		err   error
		want  string
	}{
		"listed":           {[]string{"ns2", "ns1", "vmware-system-x"}, nil, "ns1 ns2"},
		"not permitted":    {nil, errors.New("vCenter namespaces: HTTP 403"), "ns3"},
		"none on this one": {nil, nil, "ns3"},
	} {
		t.Run(name, func(t *testing.T) {
			a := onSupervisor(t, &supervisor{clusters: map[string][]string{"ns3": nil}})
			var asked []string
			a.Identity = vcenterNamespaces{names: c.names, err: c.err, asked: &asked}
			call(t, a.Handler(), "/api/signin", session, signinBody(password))
			in, _ := a.Store.Get(admin)
			if got := strings.Join(in.Access.Namespaces, " "); got != c.want || in.Missed.Text != "" {
				t.Errorf("vSphere Namespaces %q, missed %+v", got, in.Missed)
			}
			if fmt.Sprint(asked) != fmt.Sprintf("[%s 192.0.2.10]", session) {
				t.Errorf("vCenter was asked %v", asked)
			}
		})
	}
}
