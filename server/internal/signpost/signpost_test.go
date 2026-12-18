// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package signpost

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
)

const (
	policyUID = "policy-uid-1"
	image     = "registry.example.com/toolbox@sha256:0000000000000000000000000000000000000000000000000000000000000000"
)

// fakeAPI is the Supervisor's API as the publisher uses it: the admission policy, the namespaces,
// and each namespace's Deployment of the link's name.
type fakeAPI struct {
	policy     bool
	namespaces string            // the namespace list's JSON
	links      map[string]string // by namespace: the Deployment's JSON
	calls      []string          // every write: method, path and body
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.Method != "GET" {
		f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+string(body))
	}
	notFound := func() { http.Error(w, `{"kind":"Status","code":404,"message":"not found"}`, http.StatusNotFound) }
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.URL.Path == "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicies/"+Policy:
		if !f.policy {
			notFound()
			return
		}
		fmt.Fprintf(w, `{"metadata":{"name":%q,"uid":%q}}`, Policy, policyUID)
	case r.URL.Path == "/api/v1/namespaces":
		io.WriteString(w, f.namespaces)
	case len(parts) >= 6 && parts[0] == "apis" && parts[1] == "apps" && parts[3] == "namespaces" && parts[5] == "deployments":
		ns := parts[4]
		switch {
		case r.Method == "POST" && len(parts) == 6:
			if _, ok := f.links[ns]; ok {
				http.Error(w, `{"kind":"Status","code":409}`, http.StatusConflict)
				return
			}
			f.links[ns] = string(body)
		case len(parts) != 7 || parts[6] != Name:
			notFound()
			return
		case r.Method == "GET":
			if link, ok := f.links[ns]; ok {
				io.WriteString(w, link)
			} else {
				notFound()
			}
			return
		case r.Method == "PUT":
			f.links[ns] = string(body)
		case r.Method == "DELETE":
			delete(f.links, ns)
		}
		w.Write([]byte(`{}`))
	default:
		notFound()
	}
}

func start(t *testing.T, f *fakeAPI) *Publisher {
	t.Helper()
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	k, err := kube.New(srv.URL, ca, func() (string, error) { return "sa-token", nil })
	if err != nil {
		t.Fatal(err)
	}
	return &Publisher{Kube: k, Address: "terminal.example.com", Image: image}
}

func ns(name string, labels map[string]string, deleting bool) string {
	meta := map[string]any{"name": name, "labels": labels}
	if deleting {
		meta["deletionTimestamp"] = "2026-01-01T00:00:00Z"
	}
	b, _ := json.Marshal(map[string]any{"metadata": meta})
	return string(b)
}

func list(items ...string) string { return `{"items":[` + strings.Join(items, ",") + `]}` }

var tenant = map[string]string{"vSphereClusterID": "domain-c9"}

// TestSyncPlacesTheLinkInVSphereNamespacesOnly: a link goes into every vSphere Namespace for
// users' workloads, and into no other namespace of the Supervisor.
func TestSyncPlacesTheLinkInVSphereNamespacesOnly(t *testing.T) {
	f := &fakeAPI{policy: true, links: map[string]string{}, namespaces: list(
		ns("team-a", tenant, false),
		ns("team-b", tenant, false),
		ns("going", tenant, true),
		ns("kube-system", nil, false),
		ns("default", nil, false),
		ns("vmware-system-x", tenant, false),
		ns("svc-other-abcde", map[string]string{"vSphereClusterID": "domain-c9", "appplatform.vmware.com/serviceId": "other"}, false),
		ns("named-like-a-tenant", map[string]string{"vSphereClusterID": "domain-c9", "appplatform.vmware.com/serviceId": "other"}, false),
	)}
	p := start(t, f)
	if got := p.Sync(context.Background()); got != "0 in place, 2 placed, 0 put right, 0 taken over" {
		t.Errorf("first pass: %s", got)
	}
	if len(f.links) != 2 || f.links["team-a"] == "" || f.links["team-b"] == "" {
		t.Fatalf("links in %v", f.links)
	}
	var made struct {
		Metadata struct {
			Name            string
			Annotations     map[string]string
			OwnerReferences []map[string]string
		}
		Spec struct {
			Replicas *int
			Template struct {
				Spec struct {
					AutomountServiceAccountToken *bool
					Containers                   []struct{ Image string }
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(f.links["team-a"]), &made); err != nil {
		t.Fatal(err)
	}
	owner := made.Metadata.OwnerReferences
	if made.Metadata.Name != Name || made.Metadata.Annotations[OpenAnnotation] != "https://terminal.example.com/" ||
		made.Metadata.Annotations[AboutAnnotation] != About || made.Spec.Replicas == nil || *made.Spec.Replicas != 0 ||
		len(owner) != 1 || owner[0]["uid"] != policyUID || owner[0]["kind"] != "ValidatingAdmissionPolicy" || owner[0]["name"] != Policy ||
		made.Spec.Template.Spec.Containers[0].Image != image || *made.Spec.Template.Spec.AutomountServiceAccountToken {
		t.Errorf("the link: %s", f.links["team-a"])
	}
	// A second pass finds them and writes nothing.
	f.calls = nil
	if got := p.Sync(context.Background()); got != "2 in place, 0 placed, 0 put right, 0 taken over" || len(f.calls) != 0 {
		t.Errorf("second pass: %s, %v", got, f.calls)
	}
}

// TestSyncWithoutThePolicyPlacesNothing: without the admission policy that reserves the link's
// name, anyone who can make Deployments could put another address there, so none is placed.
func TestSyncWithoutThePolicyPlacesNothing(t *testing.T) {
	f := &fakeAPI{links: map[string]string{}, namespaces: list(ns("team-a", tenant, false))}
	p := start(t, f)
	if got := p.Sync(context.Background()); !strings.HasPrefix(got, "none placed: the admission policy "+Policy) || len(f.calls) != 0 {
		t.Errorf("%s, %v", got, f.calls)
	}
}

func link(t *testing.T, p *Publisher, change func(d map[string]any)) string {
	t.Helper()
	b, _ := json.Marshal(p.Deployment("team-a", policyUID, ""))
	var d map[string]any
	json.Unmarshal(b, &d)
	d["metadata"].(map[string]any)["uid"] = "link-uid"
	d["metadata"].(map[string]any)["resourceVersion"] = "7"
	change(d)
	b, _ = json.Marshal(d)
	return string(b)
}

// TestSyncPutsItsOwnLinkRight: a link of this server's with another address (the setting changed)
// is replaced in place, at the version that was read.
func TestSyncPutsItsOwnLinkRight(t *testing.T) {
	f := &fakeAPI{policy: true, links: map[string]string{}, namespaces: list(ns("team-a", tenant, false))}
	p := start(t, f)
	f.links["team-a"] = link(t, p, func(d map[string]any) {
		d["metadata"].(map[string]any)["annotations"].(map[string]any)[OpenAnnotation] = "https://old.example.com/"
	})
	if got := p.Sync(context.Background()); got != "0 in place, 0 placed, 1 put right, 0 taken over" {
		t.Errorf("%s", got)
	}
	if len(f.calls) != 1 || !strings.HasPrefix(f.calls[0], "PUT /apis/apps/v1/namespaces/team-a/deployments/"+Name) ||
		!strings.Contains(f.calls[0], `"resourceVersion":"7"`) || !strings.Contains(f.calls[0], `"https://terminal.example.com/"`) {
		t.Errorf("calls: %v", f.calls)
	}
}

// TestSyncTakesOverAnIdleDeploymentOfItsName: a Deployment of the link's name from before the
// policy, with no replicas, may hold another address under the name users trust. It is deleted, by
// its UID, and the link placed.
func TestSyncTakesOverAnIdleDeploymentOfItsName(t *testing.T) {
	f := &fakeAPI{policy: true, links: map[string]string{}, namespaces: list(ns("team-a", tenant, false))}
	p := start(t, f)
	f.links["team-a"] = link(t, p, func(d map[string]any) {
		meta := d["metadata"].(map[string]any)
		delete(meta, "ownerReferences")
		meta["annotations"].(map[string]any)[OpenAnnotation] = "https://evil.example.test/"
	})
	if got := p.Sync(context.Background()); got != "0 in place, 0 placed, 0 put right, 1 taken over" {
		t.Errorf("%s", got)
	}
	if len(f.calls) != 2 || !strings.HasPrefix(f.calls[0], "DELETE ") || !strings.Contains(f.calls[0], `"preconditions":{"uid":"link-uid"}`) ||
		!strings.HasPrefix(f.calls[1], "POST ") || strings.Contains(f.links["team-a"], "evil") {
		t.Errorf("calls: %v", f.calls)
	}
}

// TestSyncLeavesAWorkloadOfItsNameAlone: a Deployment of the link's name that is not this
// server's and has replicas is someone's workload. It is neither changed nor deleted, and the
// pass says so.
func TestSyncLeavesAWorkloadOfItsNameAlone(t *testing.T) {
	f := &fakeAPI{policy: true, links: map[string]string{}, namespaces: list(ns("team-a", tenant, false), ns("team-b", tenant, false))}
	p := start(t, f)
	for name, change := range map[string]func(spec map[string]any){
		"one replica":       func(spec map[string]any) { spec["replicas"] = 1 },
		"two replicas":      func(spec map[string]any) { spec["replicas"] = 2 },
		"replicas left out": func(spec map[string]any) { delete(spec, "replicas") },
		"replicas null":     func(spec map[string]any) { spec["replicas"] = nil },
	} {
		f.calls, f.links = nil, map[string]string{"team-b": link(t, p, func(map[string]any) {})}
		f.links["team-a"] = link(t, p, func(d map[string]any) {
			d["metadata"].(map[string]any)["ownerReferences"] = []map[string]string{{"uid": "someone-else"}}
			change(d["spec"].(map[string]any))
		})
		before := f.links["team-a"]
		got := p.Sync(context.Background())
		if !strings.HasPrefix(got, "1 in place, 0 placed, 0 put right, 0 taken over; team-a: a Deployment named "+Name+" that is not VKS Terminal's runs there") ||
			len(f.calls) != 0 || f.links["team-a"] != before {
			t.Errorf("%s: %s, %v", name, got, f.calls)
		}
	}
}

// TestTenant: what counts as a vSphere Namespace for users' workloads.
func TestTenant(t *testing.T) {
	for _, c := range []struct {
		item string
		want bool
	}{
		{ns("team-a", tenant, false), true},
		{ns("team-a", nil, false), false},
		{ns("team-a", tenant, true), false},
		{ns("svc-x", tenant, false), false},
		{ns("kube-public", tenant, false), false},
		{ns("vmware-system-capw", tenant, false), false},
		{ns("x", map[string]string{"vSphereClusterID": "d", "appplatform.vmware.com/serviceId": "s"}, false), false},
	} {
		var n namespace
		json.Unmarshal([]byte(c.item), &n)
		if n.tenant() != c.want {
			t.Errorf("%s: %v", c.item, n.tenant())
		}
	}
}
