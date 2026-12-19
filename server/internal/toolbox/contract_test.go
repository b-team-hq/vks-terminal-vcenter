// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package toolbox

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
)

func TestContractOf(t *testing.T) {
	for log, want := range map[string]int{
		"":                      0,
		"vks-terminal: ready\n": 0, // an image from before the contract had a number
		"vks-terminal: contract 1\nvks-terminal: ready\n":                               1,
		"vks-terminal: contract 1":                                                      1,
		"vks-terminal: contract 1\r\nvks-terminal: ready\r\n":                           1,
		"a warning on standard error\nvks-terminal: contract 12\nvks-terminal: ready\n": 12,
		"vks-terminal: contract 2\nvks-terminal: contract 1\n":                          2, // the first counts
		// Not the line:
		"vks-terminal: contract 0\n":          0,
		"vks-terminal: contract 01\n":         0,
		"vks-terminal: contract 1 \n":         0,
		"vks-terminal: contract one\n":        0,
		"vks-terminal: contract 1234567890\n": 0,
		" vks-terminal: contract 1\n":         0,
		"echo vks-terminal: contract 1\n":     0,
		"vks-terminal: contract 1 and more\n": 0,
		"vks-terminal: contract -1\n":         0,
		"vks-terminal: contract\n":            0,
	} {
		if got := contractOf([]byte(log)); got != want {
			t.Errorf("contractOf(%q) = %d, want %d", log, got, want)
		}
	}
}

func TestContractMismatch(t *testing.T) {
	// What this server runs: the images from before the number, and contract 1.
	for n := OldestContract; n <= NewestContract; n++ {
		if why := contractMismatch(n, OldestContract, NewestContract, "0.7.0"); why != "" {
			t.Errorf("contract %d: %s", n, why)
		}
	}
	why := contractMismatch(NewestContract+1, OldestContract, NewestContract, "0.7.0")
	for _, want := range []string{"keeps toolbox contract 2", "newer than this version of VKS Terminal for vCenter (0.7.0)",
		"toolboxes of contracts up to 1.", "to upgrade it, or to use a toolbox image made for this version"} {
		if !strings.Contains(why, want) {
			t.Errorf("a newer contract: %q lacks %q", why, want)
		}
	}
	// No contract is too old for this server yet. A later one, which runs contracts 2 to 3:
	if why := contractMismatch(4, 2, 3, "1.0.0"); !strings.Contains(why, "toolboxes of contracts up to 3.") {
		t.Errorf("a newer contract, later: %q", why)
	}
	why = contractMismatch(1, 2, 3, "1.0.0")
	for _, want := range []string{"keeps toolbox contract 1, which is too old for this version of VKS Terminal for vCenter (1.0.0)",
		"toolboxes of contracts 2 to 3.", "to use a toolbox image made for this version"} {
		if !strings.Contains(why, want) {
			t.Errorf("an older contract: %q lacks %q", why, want)
		}
	}
	if strings.Contains(why, "upgrade") {
		t.Errorf("an older contract: upgrading VKS Terminal would not help: %q", why)
	}
	if why := contractMismatch(0, 2, 2, ""); !strings.Contains(why, "is from before toolbox contracts, which is too old") ||
		!strings.Contains(why, "(dev)") || !strings.Contains(why, "toolboxes of contract 2.") {
		t.Errorf("an image from before the number: %q", why)
	}
	if why := contractMismatch(2, 2, 3, "1.0.0"); why != "" {
		t.Errorf("contract 2 of 2 to 3: %s", why)
	}
}

// logAPI serves one running pod and its log, as the Kubernetes API does: tailLines gives the last
// lines only.
type logAPI struct {
	pod      map[string]any
	log      string
	wholeErr int   // a status code for a request for the whole log, or 0
	tails    []int // the tailLines of each request for the log; 0 for the whole log
}

func (f *logAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/log") {
		json.NewEncoder(w).Encode(f.pod)
		return
	}
	if r.URL.Query().Get("container") != Container {
		http.Error(w, "which container?", http.StatusBadRequest)
		return
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tailLines"))
	f.tails = append(f.tails, tail)
	if tail == 0 && f.wholeErr != 0 {
		w.WriteHeader(f.wholeErr)
		io.WriteString(w, `{"kind":"Status","message":"no log today"}`)
		return
	}
	lines := strings.SplitAfter(f.log, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if tail > 0 && len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	io.WriteString(w, strings.Join(lines, ""))
}

func logManager(t *testing.T, api *logAPI) *Manager {
	t.Helper()
	srv := httptest.NewTLSServer(api)
	t.Cleanup(srv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	k, err := kube.New(srv.URL, ca, func() (string, error) { return "sa-token", nil })
	if err != nil {
		t.Fatal(err)
	}
	return &Manager{Kube: k, Namespace: "svc", Image: "img", Version: "0.7.0"}
}

// A toolbox that is ready gets its pod only if the server knows the contract its log names.
func TestEnsureContract(t *testing.T) {
	const user = "someone@vsphere.local"
	quiet := func(string) {}
	many := strings.Repeat("a line of the toolbox's own\n", 60)
	for _, c := range []struct {
		name, log string
		wholeErr  int
		outdated  bool
		want      PodInfo
		wantErr   []string // parts of the error; none: no error
		wantTails []int
	}{
		{name: "an image from before the number", log: "vks-terminal: ready\n",
			want: PodInfo{Name: PodName(user), UID: "uid-1"}, wantTails: []int{50}},
		{name: "contract 1", log: "vks-terminal: contract 1\nvks-terminal: ready\n",
			want: PodInfo{Name: PodName(user), UID: "uid-1"}, wantTails: []int{50}},
		{name: "contract 1 after a line of standard error",
			log:  "WARNING: something of the image's own\nvks-terminal: contract 1\nvks-terminal: ready\n",
			want: PodInfo{Name: PodName(user), UID: "uid-1"}, wantTails: []int{50}},
		{name: "a newer contract", log: "vks-terminal: contract 2\nvks-terminal: ready\n",
			wantErr: []string{"toolbox pod " + PodName(user) + " cannot be used: the toolbox image keeps toolbox contract 2",
				"VKS Terminal for vCenter (0.7.0)"}, wantTails: []int{50}},
		{name: "a pod of the image before, of contract 1", log: "vks-terminal: contract 1\nvks-terminal: ready\n", outdated: true,
			want: PodInfo{Name: PodName(user), UID: "uid-1", Outdated: true}, wantTails: []int{50}},
		{name: "a pod of the image before, of a newer contract", log: "vks-terminal: contract 2\nvks-terminal: ready\n", outdated: true,
			wantErr: []string{"keeps toolbox contract 2", "Sign out and delete toolbox, then sign in again"}, wantTails: []int{50}},
		// A long log: the last 50 lines no longer have the contract line, so the whole log is read.
		{name: "a long log, contract 1", log: "vks-terminal: contract 1\n" + many + "vks-terminal: ready\n",
			want: PodInfo{Name: PodName(user), UID: "uid-1"}, wantTails: []int{50, 0}},
		{name: "a long log, a newer contract", log: "vks-terminal: contract 3\n" + many + "vks-terminal: ready\n",
			wantErr: []string{"keeps toolbox contract 3"}, wantTails: []int{50, 0}},
		{name: "a long log from before the number", log: many + "vks-terminal: ready\n",
			want: PodInfo{Name: PodName(user), UID: "uid-1"}, wantTails: []int{50, 0}},
		{name: "a long log with the contract line near its end", log: many + "vks-terminal: contract 2\nvks-terminal: ready\n",
			wantErr: []string{"keeps toolbox contract 2"}, wantTails: []int{50}},
	} {
		api := &logAPI{pod: testPod(user, "uid-1", "Running", nil), log: c.log}
		if c.outdated {
			api.pod["spec"] = map[string]any{"containers": []any{map[string]any{"image": "the-image-before"}}}
		}
		m := logManager(t, api)
		got, err := m.Ensure(t.Context(), user, quiet)
		if len(c.wantErr) == 0 && (err != nil || got != c.want) {
			t.Errorf("%s: %+v, %v; want %+v", c.name, got, err, c.want)
		}
		if len(c.wantErr) != 0 {
			if err == nil {
				t.Errorf("%s: %+v and no error", c.name, got)
				continue
			}
			for _, part := range c.wantErr {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("%s: %q lacks %q", c.name, err, part)
				}
			}
			if !c.outdated && strings.Contains(err.Error(), "Sign out and delete toolbox") {
				t.Errorf("%s: a pod of the current image would come back the same: %q", c.name, err)
			}
		}
		if strconvs(api.tails) != strconvs(c.wantTails) {
			t.Errorf("%s: read the log with tailLines %v, want %v", c.name, api.tails, c.wantTails)
		}
	}
}

// While the whole log cannot be read, the server does not guess: it waits, then says the pod is
// not ready.
func TestEnsureContractUnread(t *testing.T) {
	const user = "someone@vsphere.local"
	api := &logAPI{pod: testPod(user, "uid-1", "Running", nil), wholeErr: http.StatusInternalServerError,
		log: "vks-terminal: contract 2\n" + strings.Repeat("a line\n", 60) + "vks-terminal: ready\n"}
	m := logManager(t, api)
	m.Ready = 50 * time.Millisecond
	got, err := m.Ensure(t.Context(), user, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "is not ready after") {
		t.Errorf("%+v, %v", got, err)
	}
	if strconvs(api.tails) != "50,0" {
		t.Errorf("read the log with tailLines %v", api.tails)
	}
}

func strconvs(n []int) string {
	s := make([]string, len(n))
	for i, v := range n {
		s[i] = strconv.Itoa(v)
	}
	return strings.Join(s, ",")
}
