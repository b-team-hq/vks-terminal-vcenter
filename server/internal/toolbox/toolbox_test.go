// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package toolbox

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPodName(t *testing.T) {
	a, b := PodName("Administrator@vsphere.local"), PodName("administrator@VSPHERE.LOCAL")
	if a != b {
		t.Errorf("case changed the name: %s, %s", a, b)
	}
	if !strings.HasPrefix(a, "toolbox-administrator-vsphere-local-") {
		t.Errorf("got %s", a)
	}
	if PodName("a.b@x") == PodName("a-b@x") {
		t.Error("names that read the same collide")
	}
	long := PodName(strings.Repeat("very-long-user-name.", 10) + "@corp.example")
	if len(long) > 63 || strings.Contains(long, "--") {
		t.Errorf("got %s (%d)", long, len(long))
	}
}

func TestPod(t *testing.T) {
	b, _ := json.Marshal(Pod("toolbox-x", "Administrator@vsphere.local", "img:1"))
	// No service account token and no service environment variables: kubectl acts only as the user.
	for _, want := range []string{`"automountServiceAccountToken":false`, `"enableServiceLinks":false`, `"medium":"Memory"`,
		`"readOnlyRootFilesystem":true`, `"requests":{"cpu":"0","memory":"0"}`, `"` + UserAnnotation + `":"Administrator@vsphere.local"`} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("pod lacks %s", want)
		}
	}
}

func TestRunsImage(t *testing.T) {
	d := func(c byte) string { return "sha256:" + strings.Repeat(string(c), 64) }
	m := &Manager{Image: "registry.example.com/vks-terminal@" + d('a')}
	for _, c := range []struct {
		image, imageID string
		want           bool
	}{
		{m.Image, "", true},
		{m.Image, "registry.example.com/vks-terminal@" + d('a'), true},
		{m.Image, "docker-pullable://other.example.com/x@" + d('a'), true},
		{m.Image, "registry.example.com/vks-terminal@" + d('b'), false},
		{"registry.example.com/vks-terminal@" + d('b'), "", false},
		{"registry.example.com/vks-terminal:1.36", "", false},
	} {
		var p pod
		p.Spec.Containers = append(p.Spec.Containers, struct {
			Image string `json:"image"`
		}{c.image})
		p.Status.ContainerStatuses = make([]struct {
			Ready   bool   `json:"ready"`
			ImageID string `json:"imageID"`
			State   struct {
				Waiting *struct {
					Reason  string `json:"reason"`
					Message string `json:"message"`
				} `json:"waiting"`
			} `json:"state"`
		}, 1)
		p.Status.ContainerStatuses[0].ImageID = c.imageID
		if got := m.runsImage(&p); got != c.want {
			t.Errorf("image %s, imageID %s: %v, want %v", c.image, c.imageID, got, c.want)
		}
	}
}

func TestShellCommand(t *testing.T) {
	c := ShellCommand("administrator-vsphere.local", 1, 5000)
	if len(c) != 7 || c[0] != "sh" || c[4] != "administrator-vsphere.local" || c[5] != "2" || c[6] != "1000" {
		t.Errorf("got %q", c[3:])
	}
}

func access() Access {
	return Access{
		Supervisor: Endpoint{Server: "https://10.96.0.1:443", CA: []byte("sv-ca"), Token: "sv-token"},
		Namespaces: []string{"ns2", "ns1"},
		Clusters: []Cluster{
			{Namespace: "ns2", Name: "b", Endpoint: Endpoint{Server: "https://192.0.2.2:6443", CA: []byte("b-ca"), Token: "b-token"}},
			{Namespace: "ns1", Name: "a", Endpoint: Endpoint{Server: "https://192.0.2.1:6443", CA: []byte("a-ca"), Token: "a-token"}},
		},
	}
}

func TestFiles(t *testing.T) {
	files, err := Files(access())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	var names []string
	for _, f := range files {
		got[f.Name] = string(f.Data)
		names = append(names, f.Name)
	}
	if strings.Join(names, " ") != "supervisor-token supervisor-ca.crt cluster-0-token cluster-0-ca.crt cluster-1-token cluster-1-ca.crt kubeconfig" {
		t.Fatalf("files %v", names)
	}
	if got["cluster-0-token"] != "a-token" || got["cluster-1-ca.crt"] != "b-ca" {
		t.Error("clusters are not in name order")
	}
	kc := got["kubeconfig"]
	for _, secret := range []string{"sv-token", "a-token", "b-token"} {
		if strings.Contains(kc, secret) {
			t.Errorf("the kubeconfig holds %s", secret)
		}
	}
	var cfg struct {
		Current  string `json:"current-context"`
		Contexts []struct {
			Name    string
			Context struct{ Cluster, User, Namespace string }
		}
		Users []struct {
			Name string
			User map[string]string
		}
	}
	if err := json.Unmarshal([]byte(kc), &cfg); err != nil {
		t.Fatal(err)
	}
	var contexts []string
	for _, c := range cfg.Contexts {
		contexts = append(contexts, c.Name)
	}
	if strings.Join(contexts, " ") != "supervisor ns1 ns2 ns1/a ns2/b" || cfg.Current != "supervisor" {
		t.Errorf("contexts %v, current %s", contexts, cfg.Current)
	}
	if cfg.Users[1].User["tokenFile"] != State+"/cluster-0-token" {
		t.Errorf("users %+v", cfg.Users)
	}
	one := access()
	one.Clusters = one.Clusters[:1]
	files, _ = Files(one)
	if !strings.Contains(string(files[len(files)-1].Data), `"current-context": "ns2/b"`) {
		t.Error("with one cluster, its context is not the current one")
	}
}

// TestSetupScript runs the setup script with sh, as the pod does (without kubectl).
func TestSetupScript(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	state, kc := filepath.Join(dir, "state"), filepath.Join(dir, "home", ".kube", "config")
	os.Mkdir(state, 0o700)
	os.WriteFile(filepath.Join(state, "cluster-7-token"), []byte("stale"), 0o600)
	os.WriteFile(filepath.Join(state, "ca-certificates.crt"), []byte("kept"), 0o644)
	files, _ := Files(access())
	run := func(input []byte) (string, error) {
		cmd := exec.Command("sh", "-c", setupScript)
		cmd.Env = append(os.Environ(), "VKS_TERMINAL_STATE="+state, "KUBECONFIG="+kc, "PATH=/usr/bin:/bin")
		cmd.Stdin = bytes.NewReader(append(input, "trailing input the script must not wait for\n"...))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(SetupInput(files)); err != nil || strings.TrimSpace(out) != "done" {
		t.Fatalf("setup: %v %s", err, out)
	}
	for _, f := range files {
		path := filepath.Join(state, f.Name)
		if f.Name == "kubeconfig" {
			path = kc
		}
		b, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(b, f.Data) {
			t.Errorf("%s: %v %q", f.Name, err, b)
			continue
		}
		if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %o", f.Name, st.Mode().Perm())
		}
	}
	if _, err := os.Stat(filepath.Join(state, "cluster-7-token")); !os.IsNotExist(err) {
		t.Error("a stale token was kept")
	}
	if _, err := os.Stat(filepath.Join(state, "ca-certificates.crt")); err != nil {
		t.Error("the toolbox's own file was removed")
	}
	if out, err := run([]byte("1\n../escape\nZm9v\n")); err == nil || !strings.Contains(out, "unexpected file") {
		t.Errorf("accepted a file outside the state folder: %v %s", err, out)
	}
	// Sign-out's wipe: the setup with no files removes every token.
	if out, err := run(SetupInput(nil)); err != nil || strings.TrimSpace(out) != "done" {
		t.Fatalf("wipe: %v %s", err, out)
	}
	left, _ := filepath.Glob(filepath.Join(state, "*-token"))
	if len(left) != 0 {
		t.Errorf("tokens left after the wipe: %v", left)
	}
	if _, err := os.Stat(filepath.Join(state, "ca-certificates.crt")); err != nil {
		t.Error("the wipe removed the toolbox's own file")
	}
}
