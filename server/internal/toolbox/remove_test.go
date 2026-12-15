// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package toolbox

import (
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
)

// fakeAPI serves one pod of user u: GET returns it (or 404), DELETE checks the UID precondition.
type fakeAPI struct {
	pod       map[string]any // nil: no pod
	deleteErr int            // a status code for DELETE to answer, or 0
	deletes   []string       // the UIDs DELETE was asked to delete
	execs     int
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/exec"):
		f.execs++
		http.Error(w, "no exec here", http.StatusBadRequest)
	case r.Method == "GET":
		if f.pod == nil {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"kind":"Status","code":404}`)
			return
		}
		json.NewEncoder(w).Encode(f.pod)
	case r.Method == "DELETE":
		var opts struct {
			Preconditions struct {
				UID string `json:"uid"`
			} `json:"preconditions"`
		}
		json.NewDecoder(r.Body).Decode(&opts)
		f.deletes = append(f.deletes, opts.Preconditions.UID)
		if f.deleteErr != 0 {
			w.WriteHeader(f.deleteErr)
			io.WriteString(w, `{"kind":"Status"}`)
			return
		}
		if f.pod == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if uid := f.pod["metadata"].(map[string]any)["uid"]; uid != opts.Preconditions.UID {
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"kind":"Status","code":409}`)
			return
		}
		f.pod = nil
		io.WriteString(w, `{}`)
	}
}

func testPod(user, uid, phase string, deleting *time.Time) map[string]any {
	md := map[string]any{"name": PodName(user), "uid": uid, "annotations": map[string]string{UserAnnotation: user}}
	if deleting != nil {
		md["deletionTimestamp"] = deleting.UTC().Format(time.RFC3339)
	}
	return map[string]any{"metadata": md, "spec": map[string]any{"containers": []any{map[string]any{"image": "img"}}},
		"status": map[string]any{"phase": phase}}
}

func testManager(t *testing.T, api *fakeAPI) *Manager {
	t.Helper()
	srv := httptest.NewTLSServer(api)
	t.Cleanup(srv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	k, err := kube.New(srv.URL, ca, func() (string, error) { return "sa-token", nil })
	if err != nil {
		t.Fatal(err)
	}
	return &Manager{Kube: k, Namespace: "svc", Image: "img"}
}

func TestRemove(t *testing.T) {
	const user = "someone@vsphere.local"
	var re *RemoveError

	// No pod: nothing to do.
	api := &fakeAPI{}
	m := testManager(t, api)
	if err := m.Remove(t.Context(), user); err != nil || len(api.deletes) != 0 {
		t.Errorf("no pod: %v, deletes %v", err, api.deletes)
	}

	// A running pod: wiped first (the fake's exec fails, which does not stop the deletion), then
	// deleted by its UID.
	api.pod = testPod(user, "uid-1", "Running", nil)
	if err := m.Remove(t.Context(), user); err != nil || api.execs != 1 || len(api.deletes) != 1 || api.deletes[0] != "uid-1" || api.pod != nil {
		t.Errorf("running pod: %v, execs %d, deletes %v", err, api.execs, api.deletes)
	}

	// A pending pod holds no tokens: no wipe; a deletion that fails says the pod holds none.
	api.pod, api.deleteErr = testPod(user, "uid-2", "Pending", nil), http.StatusForbidden
	err := m.Remove(t.Context(), user)
	if !errors.As(err, &re) || !re.Wiped || api.execs != 1 {
		t.Errorf("pending pod, failed deletion: %v (%+v), execs %d", err, re, api.execs)
	}

	// A running pod whose wipe and deletion both fail: not wiped, and both are in the error.
	api.pod = testPod(user, "uid-3", "Running", nil)
	err = m.Remove(t.Context(), user)
	if !errors.As(err, &re) || re.Wiped || !strings.Contains(err.Error(), "removing its tokens failed too") {
		t.Errorf("running pod, failed wipe and deletion: %v (%+v)", err, re)
	}

	// A pod whose host does not answer may hold the tokens.
	api.pod = testPod(user, "uid-4", "Unknown", nil)
	if err := m.Remove(t.Context(), user); !errors.As(err, &re) || re.Wiped {
		t.Errorf("unknown pod: %v", err)
	}

	// A pod replaced between the read and the deletion is not deleted.
	api.deleteErr = http.StatusConflict
	api.pod = testPod(user, "uid-5", "Pending", nil)
	if err := m.Remove(t.Context(), user); !errors.As(err, &re) || !strings.Contains(err.Error(), "replaced") {
		t.Errorf("replaced pod: %v", err)
	}
	api.deleteErr = 0

	// A pod being deleted is left to go, until it has taken too long.
	recent, old := time.Now().Add(-time.Minute), time.Now().Add(-10*time.Minute)
	api.pod, api.deletes = testPod(user, "uid-6", "Running", &recent), nil
	if err := m.Remove(t.Context(), user); err != nil || len(api.deletes) != 0 {
		t.Errorf("pod being deleted: %v, deletes %v", err, api.deletes)
	}
	api.pod = testPod(user, "uid-7", "Running", &old)
	if err := m.Remove(t.Context(), user); !errors.As(err, &re) || !strings.Contains(err.Error(), "has been deleting since") {
		t.Errorf("stuck pod: %v", err)
	}

	// Someone else's pod under the user's pod name is not touched.
	api.pod, api.deletes = testPod("other@vsphere.local", "uid-8", "Running", nil), nil
	if err := m.Remove(t.Context(), user); err == nil || len(api.deletes) != 0 {
		t.Errorf("another user's pod: %v, deletes %v", err, api.deletes)
	}
}
