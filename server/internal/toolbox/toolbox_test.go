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
		// A pod made for another image is kept as outdated; one whose spec names the image but
		// that ran another digest is not outdated, and is replaced.
		if got := outdated(&p, m.Image); got != (c.image != m.Image) {
			t.Errorf("image %s: outdated %v", c.image, got)
		}
	}
}

func TestShellCommand(t *testing.T) {
	c := ShellCommand("administrator-vsphere.local", 1, 5000, false)
	if len(c) != 7 || c[0] != "sh" || c[4] != "administrator-vsphere.local" || c[5] != "2" || c[6] != "1000" {
		t.Errorf("got %q", c[3:])
	}
	c = ShellCommand("administrator-vsphere.local", 1, 5000, true)
	if strings.Join(c, " ") != ShellProgram+" administrator-vsphere.local 2 1000" {
		t.Errorf("got %q", c)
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
	a, b := clusterFile("ns1", "a"), clusterFile("ns2", "b")
	if strings.Join(names, " ") != "supervisor-token supervisor-ca.crt "+a+"-token "+a+"-ca.crt "+b+"-token "+b+"-ca.crt kubeconfig" {
		t.Fatalf("files %v", names)
	}
	if got[a+"-token"] != "a-token" || got[b+"-ca.crt"] != "b-ca" {
		t.Error("a cluster's files do not hold its token and CA")
	}
	if clusterFile("ns1", "a") == clusterFile("ns1a", "") || !strings.HasPrefix(a, "cluster-") {
		t.Errorf("cluster file names %s, %s", a, clusterFile("ns1a", ""))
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
	if cfg.Users[1].User["tokenFile"] != State+"/"+a+"-token" {
		t.Errorf("users %+v", cfg.Users)
	}
	one := access()
	one.Clusters = one.Clusters[:1]
	files, _ = Files(one)
	if !strings.Contains(string(files[len(files)-1].Data), `"current-context": "ns2/b"`) {
		t.Error("with one cluster, its context is not the current one")
	}
}

func TestFilesKeep(t *testing.T) {
	acc := access()
	acc.Clusters[0].Token, acc.Clusters[0].KeepToken = "", true
	files, err := Files(acc)
	if err != nil {
		t.Fatal(err)
	}
	keep := clusterFile("ns2", "b") + "-token"
	for _, f := range files {
		if f.Keep != (f.Name == keep) {
			t.Errorf("%s: keep %v", f.Name, f.Keep)
		}
	}
	if in := string(SetupInput(files)); !strings.Contains(in, keep+"\n-\n") {
		t.Errorf("the setup input does not keep %s:\n%s", keep, in)
	}
	w := acc.WithoutTokens()
	if w.Supervisor.Token != "" || w.Clusters[1].Token != "" || w.Clusters[0].KeepToken || acc.Clusters[1].Token != "a-token" {
		t.Errorf("WithoutTokens: %+v (from %+v)", w, acc)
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
	// A later setup that could read cluster ns1/a but not ns2/b: b's token is kept, a's replaced.
	partial := access()
	partial.Clusters[0].Token, partial.Clusters[0].KeepToken = "", true // ns2/b
	partial.Clusters[1].Token = "a-token-2"
	files2, _ := Files(partial)
	if out, err := run(SetupInput(files2)); err != nil || strings.TrimSpace(out) != "done" {
		t.Fatalf("partial setup: %v %s", err, out)
	}
	if b, _ := os.ReadFile(filepath.Join(state, clusterFile("ns2", "b")+"-token")); string(b) != "b-token" {
		t.Errorf("the kept token is %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(state, clusterFile("ns1", "a")+"-token")); string(b) != "a-token-2" {
		t.Errorf("the new token is %q", b)
	}
	// Then ns2/b is gone: its files go.
	gone := access()
	gone.Clusters = gone.Clusters[1:] // ns1/a only
	files3, _ := Files(gone)
	if out, err := run(SetupInput(files3)); err != nil || strings.TrimSpace(out) != "done" {
		t.Fatalf("setup: %v %s", err, out)
	}
	if left, _ := filepath.Glob(filepath.Join(state, clusterFile("ns2", "b")+"-*")); len(left) != 0 {
		t.Errorf("the files of a cluster that is gone were kept: %v", left)
	}
	if out, err := run([]byte("1\nkubeconfig\n-\n")); err == nil || !strings.Contains(out, "cannot be kept") {
		t.Errorf("kept the kubeconfig: %v %s", err, out)
	}
	if out, err := run([]byte("1\ncluster-../x-token\nZm9v\n")); err == nil || !strings.Contains(out, "unexpected file") {
		t.Errorf("accepted a cluster file outside the state folder: %v %s", err, out)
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

// TestSetupScriptKeepsLostContext runs the setup script with kubectl: when the user's current
// context is gone from the new kubeconfig, kubectl must not move to the one cluster that is left.
func TestSetupScriptKeepsLostContext(t *testing.T) {
	kubectl, err := exec.LookPath("kubectl")
	if err != nil {
		t.Skip("no kubectl")
	}
	dir := t.TempDir()
	state, kc := filepath.Join(dir, "state"), filepath.Join(dir, "home", ".kube", "config")
	os.Mkdir(state, 0o700)
	setup := func(a Access) {
		t.Helper()
		files, err := Files(a)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-c", setupScript)
		cmd.Env = append(os.Environ(), "VKS_TERMINAL_STATE="+state, "KUBECONFIG="+kc,
			"PATH="+filepath.Dir(kubectl)+":/usr/bin:/bin")
		cmd.Stdin = bytes.NewReader(SetupInput(files))
		if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "done" {
			t.Fatalf("setup: %v %s", err, out)
		}
	}
	current := func() string {
		t.Helper()
		cmd := exec.Command(kubectl, "config", "current-context")
		cmd.Env = append(os.Environ(), "KUBECONFIG="+kc)
		out, _ := cmd.Output()
		return strings.TrimSpace(string(out))
	}
	cluster := func(ns, name string) Cluster {
		return Cluster{Namespace: ns, Name: name, Endpoint: Endpoint{Server: "https://" + name + ".example:6443", Token: name + "-token"}}
	}
	sup := Endpoint{Server: "https://sv.example:6443", Token: "sv-token"}
	// First use, one cluster: that cluster is the current context.
	setup(Access{Supervisor: sup, Clusters: []Cluster{cluster("ns", "a")}})
	if c := current(); c != "ns/a" {
		t.Fatalf("first use: current context %q", c)
	}
	// A second cluster appears: the user's choice stays.
	setup(Access{Supervisor: sup, Clusters: []Cluster{cluster("ns", "a"), cluster("ns", "b")}})
	if c := current(); c != "ns/a" {
		t.Fatalf("after adding ns/b: current context %q", c)
	}
	// ns/a goes, leaving ns/b alone: the current context must not become ns/b.
	setup(Access{Supervisor: sup, Clusters: []Cluster{cluster("ns", "b")}})
	if c := current(); c != "ns/a" {
		t.Fatalf("after ns/a went: current context %q, want the lost ns/a", c)
	}
	cmd := exec.Command(kubectl, "get", "pods")
	cmd.Env = append(os.Environ(), "KUBECONFIG="+kc)
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "context was not found") {
		t.Errorf("kubectl with a lost context: %v %s", err, out)
	}
	// The user picks ns/b: later setups keep it.
	cmd = exec.Command(kubectl, "config", "use-context", "ns/b")
	cmd.Env = append(os.Environ(), "KUBECONFIG="+kc)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("use-context: %v %s", err, out)
	}
	setup(Access{Supervisor: sup, Clusters: []Cluster{cluster("ns", "b")}})
	if c := current(); c != "ns/b" {
		t.Errorf("after choosing ns/b: current context %q", c)
	}
}

// TestSetupScriptKeepsNamespaces runs the setup script with kubectl: a namespace the user chose for
// a context (kubens, or kubectl config set-context --namespace) survives a later setup, while that
// context is still there.
func TestSetupScriptKeepsNamespaces(t *testing.T) {
	kubectl, err := exec.LookPath("kubectl")
	if err != nil {
		t.Skip("no kubectl")
	}
	dir := t.TempDir()
	state, kc := filepath.Join(dir, "state"), filepath.Join(dir, "home", ".kube", "config")
	os.Mkdir(state, 0o700)
	env := append(os.Environ(), "VKS_TERMINAL_STATE="+state, "KUBECONFIG="+kc,
		"PATH="+filepath.Dir(kubectl)+":/usr/bin:/bin")
	setup := func(a Access) {
		t.Helper()
		files, err := Files(a)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", "-c", setupScript)
		cmd.Env = env
		cmd.Stdin = bytes.NewReader(SetupInput(files))
		if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "done" {
			t.Fatalf("setup: %v %s", err, out)
		}
	}
	kube := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(kubectl, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("kubectl %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	namespace := func(context string) string {
		t.Helper()
		return kube("config", "view", "-o", `jsonpath={.contexts[?(@.name=="`+context+`")].context.namespace}`)
	}
	cluster := func(ns, name string) Cluster {
		return Cluster{Namespace: ns, Name: name, Endpoint: Endpoint{Server: "https://" + name + ".example:6443", Token: name + "-token"}}
	}
	sup := Endpoint{Server: "https://sv.example:6443", Token: "sv-token"}
	access := Access{Supervisor: sup, Namespaces: []string{"ns"}, Clusters: []Cluster{cluster("ns", "a"), cluster("ns", "b")}}
	setup(access)
	// The user picks namespaces, as kubens does: one for cluster ns/a, another for the vSphere
	// Namespace's context. ns/b keeps none.
	kube("config", "use-context", "ns/a")
	kube("config", "set-context", "ns/a", "--namespace=apps")
	kube("config", "set-context", "ns", "--namespace=other")
	setup(access)
	if c := kube("config", "current-context"); c != "ns/a" {
		t.Errorf("current context %q", c)
	}
	for context, want := range map[string]string{"ns/a": "apps", "ns": "other", "ns/b": "", "supervisor": ""} {
		if got := namespace(context); got != want {
			t.Errorf("%s: namespace %q, want %q", context, got, want)
		}
	}
	// ns/a goes and comes back: its context is new, with no namespace chosen.
	setup(Access{Supervisor: sup, Namespaces: []string{"ns"}, Clusters: []Cluster{cluster("ns", "b")}})
	setup(access)
	if got := namespace("ns/a"); got != "" {
		t.Errorf("ns/a after it came back: namespace %q", got)
	}
	if got := namespace("ns"); got != "other" {
		t.Errorf("ns after two setups: namespace %q", got)
	}
}
