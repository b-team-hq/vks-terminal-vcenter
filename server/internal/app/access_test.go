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
	wide     bool                // the user may list the clusters of every vSphere Namespace
	unready  map[string]bool     // clusters still being made, by <namespace>/<name>
	remade   map[string]bool     // clusters deleted and made again under the same name
}

// items are a vSphere Namespace's clusters as the Kubernetes API lists them.
func (s *supervisor) items(ns string) []any {
	items := []any{}
	for _, c := range s.clusters[ns] {
		name := ns + "/" + c
		items = append(items, map[string]any{
			"metadata": map[string]string{"namespace": ns, "name": c, "uid": fmt.Sprintf("uid of %s, %v", name, s.remade[name])},
			"status":   map[string]bool{"controlPlaneReady": !s.unready[name]},
		})
	}
	return items
}

func (s *supervisor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.URL.Path == "/apis/cluster.x-k8s.io/v1beta1/clusters" {
		if !s.wide {
			http.Error(w, `{"kind":"Status","code":403}`, http.StatusForbidden)
			return
		}
		items := []any{}
		for ns := range s.clusters {
			items = append(items, s.items(ns)...)
		}
		json.NewEncoder(w).Encode(map[string]any{"items": items})
		return
	}
	if ns, ok := strings.CutPrefix(r.URL.Path, "/apis/cluster.x-k8s.io/v1beta1/namespaces/"); ok {
		ns = strings.TrimSuffix(ns, "/clusters")
		if code := s.listErr[ns]; code != 0 {
			http.Error(w, `{"kind":"Status","message":"made up"}`, code)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"items": s.items(ns)})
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
	if in.Missed.Text != "1 cluster could not be signed in to again. The clusters in 1 vSphere Namespace could not be listed. Sign in again to try once more." ||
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
	if in.Missed.Text != "2 clusters could not be added. Sign in again to try once more." {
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
		again.Missed.Text != "Your vSphere Namespaces and clusters could not be listed. Sign in again to try once more." {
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

// TestWatch: while a terminal is open, the page hears of clusters made since the sign-in once they are
// ready, and of nothing the sign-in dealt with; signing in again adds them. The login service is not
// asked meanwhile.
func TestWatch(t *testing.T) {
	for _, wide := range []bool{false, true} {
		t.Run(fmt.Sprintf("every vSphere Namespace %v", wide), func(t *testing.T) {
			s := &supervisor{wide: wide, clusters: map[string][]string{"ns1": {"a", "b", "made"}, "svc-x": {"its-own"}},
				loginErr: map[string]int{"ns1/b": 500, "ns1/made": 500}, unready: map[string]bool{"ns1/made": true}}
			a := onSupervisor(t, s)
			a.WatchEvery = 5 * time.Millisecond
			h := a.Handler()
			call(t, h, "/api/signin", session, signinBody(password))
			// A cluster still being made is nothing to warn of.
			in, _ := a.Store.Get(admin)
			if got := gotClusters(in.Access, false); got != "ns1/a" || in.Missed.Text != "1 cluster could not be added. Sign in again to try once more." {
				t.Errorf("clusters %q, missed %q", got, in.Missed.Text)
			}
			change := func(f func()) { s.mu.Lock(); defer s.mu.Unlock(); f() }
			var logins int
			change(func() { logins = s.next })

			ctx, cancel := context.WithCancel(context.Background())
			told, ended := make(chan message, 100), make(chan struct{})
			go func() { a.watch(ctx, admin, func(m message) { told <- m }); close(ended) }()
			next := func(want string, names ...string) {
				t.Helper()
				select {
				case m := <-told:
					if m.Type != "notice" || m.ID != "new" || m.Code != "signin" || m.Text != want || !slices.Equal(m.Details, names) {
						t.Errorf("told %+v, want %q %q", m, want, names)
					}
				case <-time.After(5 * time.Second):
					t.Errorf("told nothing, want %q", want)
				}
			}
			next("") // at once, so that the page drops what an earlier connection said
			change(func() { delete(s.unready, "ns1/made"); delete(s.loginErr, "ns1/made") })
			next("1 new cluster. Sign in again to add it. Your toolbox and files stay.", "ns1/made")
			change(func() { s.remade = map[string]bool{"ns1/a": true} })
			next("2 new clusters. Sign in again to add them. Your toolbox and files stay.", "ns1/a", "ns1/made")
			if wide {
				change(func() { s.clusters["ns2"] = []string{"c"} })
				next("3 new clusters. Sign in again to add them. Your toolbox and files stay.", "ns1/a", "ns1/made", "ns2/c")
			} else {
				// What cannot be read is not taken to be gone.
				change(func() { s.listErr = map[string]int{"ns1": 503} })
				time.Sleep(50 * time.Millisecond)
				change(func() { s.listErr = nil })
			}
			change(func() {
				if s.next != logins {
					t.Errorf("the watch asked the login service %d times", s.next-logins)
				}
			})
			call(t, h, "/api/signin", session, signinBody(password))
			next("")
			in, _ = a.Store.Get(admin)
			want := "ns1/a ns1/made"
			if wide {
				want += " ns2/c"
			}
			if got := gotClusters(in.Access, false); got != want {
				t.Errorf("clusters after signing in again %q, want %q", got, want)
			}
			time.Sleep(50 * time.Millisecond)
			cancel()
			<-ended
			if len(told) != 0 {
				t.Errorf("told more: %+v", <-told)
			}
		})
	}
}
