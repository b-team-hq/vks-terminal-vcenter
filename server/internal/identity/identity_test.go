// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package identity

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeVCenter answers the calls Check makes, for one valid session token.
type fakeVCenter struct {
	mu        sync.Mutex
	has       bool
	fault     string // HasPrivilegeOnEntity answers HTTP 500 with a fault of this type
	loggedOut bool
	calls     []string
}

func (f *fakeVCenter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	body, _ := io.ReadAll(r.Body)
	switch r.URL.Path {
	case "/sdk/vim25/" + Release + "/ServiceInstance/ServiceInstance/content":
		io.WriteString(w, `{"about":{"instanceUuid":"vc-uuid"},"rootFolder":{"_typeName":"ManagedObjectReference","type":"Folder","value":"group-d1"}}`)
	case "/api/ui/vcenter/session/clone-ticket":
		if r.Header.Get("vmware-api-session-id") != "good-session" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if !strings.Contains(string(body), `"vc-uuid"`) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		io.WriteString(w, `{"session_clone_ticket":"ticket-1"}`)
	case "/sdk/vim25/" + Release + "/SessionManager/SessionManager/CloneSession":
		if !strings.Contains(string(body), `"ticket-1"`) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("vmware-api-session-id", "cloned")
		io.WriteString(w, `{"key":"k1","userName":"VSPHERE.LOCAL\\Administrator","fullName":"Administrator vsphere.local"}`)
	case "/sdk/vim25/" + Release + "/AuthorizationManager/AuthorizationManager/HasPrivilegeOnEntity":
		var in struct {
			Entity    struct{ Value string }
			SessionID string `json:"sessionId"`
			PrivID    []string
		}
		json.Unmarshal(body, &in)
		if r.Header.Get("vmware-api-session-id") != "cloned" || in.Entity.Value != "group-d1" || in.SessionID != "k1" ||
			len(in.PrivID) != 1 || in.PrivID[0] != "Namespaces.Manage" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if f.fault != "" {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]any{"_typeName": f.fault, "privilegeId": "System.View"})
			return
		}
		json.NewEncoder(w).Encode([]bool{f.has})
	case "/api/vcenter/namespaces-user/namespaces":
		if r.Method != "GET" || r.Header.Get("vmware-api-session-id") != "cloned" || f.loggedOut {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if !f.has {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		io.WriteString(w, `[{"namespace":"ns1","master_host":"192.0.2.10"},{"namespace":"elsewhere","master_host":"192.0.2.11"},
			{"namespace":"ns2","master_host":"192.0.2.10"}]`)
	case "/sdk/vim25/" + Release + "/SessionManager/SessionManager/Logout":
		f.loggedOut = r.Header.Get("vmware-api-session-id") == "cloned"
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func checker(t *testing.T, f *fakeVCenter) *Checker {
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	return New(strings.TrimPrefix(srv.URL, "https://"), srv.Client())
}

func TestCheck(t *testing.T) {
	f := &fakeVCenter{has: true}
	u, err := checker(t, f).Check(context.Background(), "good-session", "Namespaces.Manage")
	if err != nil {
		t.Fatal(err)
	}
	if u.Name != "Administrator@vsphere.local" || u.FullName != "Administrator vsphere.local" {
		t.Errorf("got %+v", u)
	}
	if !f.loggedOut {
		t.Error("the cloned session was not logged out")
	}
}

func TestCheckNoPrivilege(t *testing.T) {
	f := &fakeVCenter{has: false}
	_, err := checker(t, f).Check(context.Background(), "good-session", "Namespaces.Manage")
	var pe *PrivilegeError
	if !errors.As(err, &pe) || pe.User != "Administrator@vsphere.local" {
		t.Fatalf("got %v", err)
	}
	if !f.loggedOut {
		t.Error("the cloned session was not logged out")
	}
}

// A user with no role on vCenter's root folder may not even ask: vCenter answers NoPermission in
// place of false. That user lacks the privilege, and is told so; any other fault stays an error.
func TestCheckNoPermissionToAsk(t *testing.T) {
	f := &fakeVCenter{has: true, fault: "NoPermission"}
	_, err := checker(t, f).Check(context.Background(), "good-session", "Namespaces.Manage")
	var pe *PrivilegeError
	if !errors.As(err, &pe) || pe.User != "Administrator@vsphere.local" || pe.Privilege != "Namespaces.Manage" {
		t.Fatalf("NoPermission: got %v", err)
	}
	if !f.loggedOut {
		t.Error("the cloned session was not logged out")
	}

	f = &fakeVCenter{has: true, fault: "ManagedObjectNotFound"}
	_, err = checker(t, f).Check(context.Background(), "good-session", "Namespaces.Manage")
	if err == nil || errors.As(err, &pe) || err.Error() != "vCenter HasPrivilegeOnEntity: HTTP 500 ManagedObjectNotFound" {
		t.Fatalf("another fault: got %v", err)
	}
}

// Namespaces lists the vSphere Namespaces of the one Supervisor, with a session that is logged out.
func TestNamespaces(t *testing.T) {
	for _, supervisor := range []string{"192.0.2.10", "192.0.2.10:443"} {
		f := &fakeVCenter{has: true}
		names, err := checker(t, f).Namespaces(context.Background(), "good-session", supervisor)
		if err != nil || strings.Join(names, " ") != "ns1 ns2" {
			t.Errorf("%s: got %v, %v", supervisor, names, err)
		}
		if !f.loggedOut {
			t.Error("the cloned session was not logged out")
		}
	}
	f := &fakeVCenter{}
	if names, err := checker(t, f).Namespaces(context.Background(), "good-session", "192.0.2.10"); err == nil || len(names) != 0 || !f.loggedOut {
		t.Errorf("not permitted: got %v, %v, logged out %v", names, err, f.loggedOut)
	}
	if _, err := checker(t, f).Namespaces(context.Background(), "bad", "192.0.2.10"); !errors.Is(err, ErrSession) {
		t.Errorf("a bad session: got %v", err)
	}
}

func TestCheckBadSession(t *testing.T) {
	f := &fakeVCenter{has: true}
	c := checker(t, f)
	for _, token := range []string{"bad", "", strings.Repeat("x", 5000)} {
		if _, err := c.Check(context.Background(), token, "Namespaces.Manage"); !errors.Is(err, ErrSession) {
			t.Errorf("token of %d characters: got %v", len(token), err)
		}
	}
}

func TestPrincipal(t *testing.T) {
	for in, want := range map[string]string{
		`VSPHERE.LOCAL\Administrator`: "Administrator@vsphere.local",
		`CORP.EXAMPLE\jdoe`:           "jdoe@corp.example",
		"jdoe@corp.example":           "jdoe@corp.example",
	} {
		if got := Principal(in); got != want {
			t.Errorf("Principal(%q) = %q, want %q", in, got, want)
		}
	}
	if !SameUser("Administrator@vsphere.local", "administrator@VSPHERE.LOCAL") || SameUser("a@x", "b@x") {
		t.Error("SameUser")
	}
}
