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
	"regexp"
	"strconv"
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

// podPath is the PATH of a pod, as far as the setup script needs it, with kubectl. The tests run the
// script as in a toolbox image without vks-terminal-kubeconfig, or, with the path of that program (a
// build of runtime/vks-terminal-kubeconfig in vks-terminal-toolbox) in $VKS_TERMINAL_KUBECONFIG, as in an
// image with it.
func podPath(kubectl string) string {
	path := filepath.Dir(kubectl) + ":/usr/bin:/bin"
	if helper := os.Getenv("VKS_TERMINAL_KUBECONFIG"); helper != "" {
		path = filepath.Dir(helper) + ":" + path
	}
	return path
}

// TestSetupScriptHelper: what the setup script asks of the toolbox image's vks-terminal-kubeconfig,
// that it puts no kubeconfig in place that the program failed on, and that it does the job itself
// when the program has no replace (exit status 2).
func TestSetupScriptHelper(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	state, bin, kc, log := filepath.Join(dir, "state"), filepath.Join(dir, "bin"), filepath.Join(dir, "config"), filepath.Join(dir, "log")
	os.Mkdir(state, 0o700)
	os.Mkdir(bin, 0o700)
	program := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// With the program in the image, the script itself runs no kubectl.
	program("kubectl", "echo ran kubectl >&2; exit 1\n")
	program("vks-terminal-kubeconfig", `[ $# = 3 ] && [ "$1" = replace ] && [ "$2" = "$KUBECONFIG" ] || exit 2
echo "$(cat "$2") kept" > "$3" && mv "$3" "$2"
`)
	setup := func() (string, error) {
		cmd := exec.Command("sh", "-c", setupScript)
		cmd.Env = append(os.Environ(), "VKS_TERMINAL_STATE="+state, "KUBECONFIG="+kc, "PATH="+bin+":/usr/bin:/bin", "LOG="+log)
		cmd.Stdin = bytes.NewReader(SetupInput([]File{{Name: "kubeconfig", Data: []byte("new\n")}}))
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	// The pod's first kubeconfig is as it was sent; each later one goes through the program.
	for _, want := range []string{"new\n", "new kept\n", "new kept kept\n"} {
		if out, err := setup(); err != nil || out != "done" {
			t.Fatalf("setup: %v %s", err, out)
		}
		if b, _ := os.ReadFile(kc); string(b) != want {
			t.Errorf("kubeconfig %q, want %q", b, want)
		}
	}
	program("vks-terminal-kubeconfig", "echo broken > \"$3\"; echo out of order >&2; exit 1\n")
	if out, err := setup(); err == nil || out != "out of order" {
		t.Errorf("the program failed, the setup did not: %v %s", err, out)
	}
	if b, _ := os.ReadFile(kc); string(b) != "new kept kept\n" {
		t.Errorf("after a failure, the kubeconfig is %q", b)
	}

	// A program without replace: the script does the job with kubectl, which reads no kuberc.
	program("vks-terminal-kubeconfig", "echo usage >&2; exit 2\n")
	program("kubectl", `echo "KUBECTL_KUBERC=$KUBECTL_KUBERC $*" | tr '\n' ' ' >> "$LOG"; echo >> "$LOG"
case "$*" in
  *"config view --minify=false "*) printf 'chosen\n';;
  *"config view "*) echo "config view without --minify=false" >&2; exit 1;;
esac
`)
	if out, err := setup(); err != nil || !strings.HasSuffix(out, "done") {
		t.Fatalf("setup without replace: %v %s", err, out)
	}
	if b, _ := os.ReadFile(kc); string(b) != "new\n" {
		t.Errorf("without replace, the kubeconfig is %q", b)
	}
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "config set -- current-context chosen") {
		t.Errorf("without replace, kubectl ran:\n%s", b)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if !strings.HasPrefix(line, "KUBECTL_KUBERC=false ") {
			t.Errorf("kubectl with a kuberc: %s", line)
		}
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
			"PATH="+podPath(kubectl))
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

// setupPod is a pod's files, for running the setup script with the real kubectl.
type setupPod struct {
	t                 *testing.T
	kubectl, kubeconf string
	env               []string
	supervisor        Endpoint
	a, b              Cluster
}

// newSetupPod makes an empty pod; it skips the test without kubectl.
func newSetupPod(t *testing.T) *setupPod {
	t.Helper()
	kubectl, err := exec.LookPath("kubectl")
	if err != nil {
		t.Skip("no kubectl")
	}
	dir := t.TempDir()
	state, kc := filepath.Join(dir, "state"), filepath.Join(dir, "home", ".kube", "config")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	cluster := func(name string) Cluster {
		return Cluster{Namespace: "ns", Name: name, Endpoint: Endpoint{Server: "https://" + name + ".example:6443", Token: name + "-token"}}
	}
	return &setupPod{t: t, kubectl: kubectl, kubeconf: kc, a: cluster("a"), b: cluster("b"),
		supervisor: Endpoint{Server: "https://sv.example:6443", Token: "sv-token"},
		env: append(os.Environ(), "VKS_TERMINAL_STATE="+state, "KUBECONFIG="+kc,
			"PATH="+podPath(kubectl))}
}

// setup runs the setup script for the clusters, with more environment variables if given.
func (p *setupPod) setup(clusters []Cluster, env ...string) (string, error) {
	p.t.Helper()
	files, err := Files(Access{Supervisor: p.supervisor, Namespaces: []string{"ns"}, Clusters: clusters})
	if err != nil {
		p.t.Fatal(err)
	}
	// The script runs as process $SETUP_PID, for a shim to kill.
	cmd := exec.Command("sh", "-c", `SETUP_PID=$$ exec sh -c "$0"`, setupScript)
	cmd.Env = append(append([]string(nil), p.env...), env...)
	cmd.Stdin = bytes.NewReader(SetupInput(files))
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (p *setupPod) mustSetup(clusters ...Cluster) {
	p.t.Helper()
	if out, err := p.setup(clusters); err != nil || out != "done" {
		p.t.Fatalf("setup: %v %s", err, out)
	}
}

// kube runs kubectl as the user's shell does.
func (p *setupPod) kube(args ...string) (string, error) {
	cmd := exec.Command(p.kubectl, args...)
	cmd.Env = p.env
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (p *setupPod) mustKube(args ...string) string {
	p.t.Helper()
	out, err := p.kube(args...)
	if err != nil {
		p.t.Fatalf("kubectl %v: %v %s", args, err, out)
	}
	return out
}

// shim puts a kubectl in front of the real one: the script body runs with $real set. It returns
// the PATH that finds it.
func (p *setupPod) shim(body string) string {
	p.t.Helper()
	dir := p.t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte("#!/bin/sh\nreal='"+p.kubectl+"'\n"+body), 0o755); err != nil {
		p.t.Fatal(err)
	}
	return "PATH=" + dir + ":" + podPath(p.kubectl)
}

var (
	currentLine   = regexp.MustCompile(`(?m)^\s*"?current-context"?: *"?([^",\n]*)`)
	namespaceOfNS = `jsonpath={.contexts[?(@.name=="ns")].context.namespace}`
)

// TestSetupScriptConcurrentReads reads the kubeconfig without pause, as kubectl commands running
// beside the setup do, while clusters come and go: every read finds a whole file with the context
// the user chose, also when that context has gone.
func TestSetupScriptConcurrentReads(t *testing.T) {
	for _, c := range []struct {
		name   string
		chosen string
		steps  func(p *setupPod) [][]Cluster
	}{
		// Files alone would choose supervisor for two clusters, and the only cluster for one.
		{"expansion", "ns/a", func(p *setupPod) [][]Cluster { return [][]Cluster{{p.a, p.b}, {p.a}} }},
		{"contraction", "ns/a", func(p *setupPod) [][]Cluster { return [][]Cluster{{p.a, p.b}, {p.b}} }},
		{"all clusters gone", "ns/a", func(p *setupPod) [][]Cluster { return [][]Cluster{{p.a}, {}} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newSetupPod(t)
			p.mustSetup(p.a)
			p.mustKube("config", "use-context", c.chosen)
			stop, read := make(chan struct{}), make(chan map[string]int)
			go func() {
				seen := map[string]int{}
				for {
					select {
					case <-stop:
						read <- seen
						return
					default:
					}
					b, err := os.ReadFile(p.kubeconf)
					if err != nil {
						seen["error: "+err.Error()]++
					} else if m := currentLine.FindSubmatch(b); m == nil {
						seen["no current context"]++
					} else {
						seen[string(m[1])]++
					}
				}
			}()
			for range 5 {
				for _, clusters := range c.steps(p) {
					p.mustSetup(clusters...)
				}
			}
			close(stop)
			seen := <-read
			if len(seen) != 1 || seen[c.chosen] == 0 {
				t.Errorf("reads during the setups found %v, want only %s", seen, c.chosen)
			}
		})
	}
}

// TestSetupScriptInterrupted stops the setup at each kubectl command it runs, and makes each fail:
// the kubeconfig in place keeps the user's choices every time, and the next setup completes. Only
// when kubectl cannot read the old kubeconfig (command 1) are they lost, to no current context, and
// not with vks-terminal-kubeconfig, which reads it again.
func TestSetupScriptInterrupted(t *testing.T) {
	for _, how := range []struct{ name, stop string }{
		{"killed", "kill -9 $SETUP_PID; exit 1"},
		{"kubectl fails", "echo no >&2; exit 1"},
	} {
		// More commands than the script runs: the last rounds are not interrupted.
		for at := 1; at <= 6; at++ {
			context, namespace := "ns/a", "apps"
			if at == 1 && how.name != "killed" && os.Getenv("VKS_TERMINAL_KUBECONFIG") == "" {
				context, namespace = "", "ns"
			}
			p := newSetupPod(t)
			p.mustSetup(p.a, p.b)
			p.mustKube("config", "use-context", "ns/a")
			p.mustKube("config", "set-context", "ns", "--namespace=apps")
			count := filepath.Join(t.TempDir(), "count")
			path := p.shim(`c=$(($(cat "$COUNT" 2>/dev/null || echo 0) + 1)); echo $c > "$COUNT"
if [ $c = ` + strconv.Itoa(at) + ` ]; then ` + how.stop + `; fi
exec "$real" "$@"
`)
			out, err := p.setup([]Cluster{p.b}, "COUNT="+count, path)
			if got := p.mustKube("config", "view", "-o", "jsonpath={.current-context}"); got != context {
				t.Errorf("%s at command %d (%v %s): current context %q", how.name, at, err, out, got)
			}
			p.mustSetup(p.b)
			if got := p.mustKube("config", "view", "-o", "jsonpath={.current-context}"); got != context {
				t.Errorf("%s at command %d, then a setup: current context %q", how.name, at, got)
			}
			if got := p.mustKube("config", "view", "-o", namespaceOfNS); got != namespace {
				t.Errorf("%s at command %d, then a setup: namespace %q", how.name, at, got)
			}
			if left, _ := filepath.Glob(p.kubeconf + ".*"); len(left) != 0 {
				t.Errorf("%s at command %d, then a setup: left %v", how.name, at, left)
			}
		}
	}
}

// TestSetupScriptKeepsChoices: the namespace chosen for a context is in the new kubeconfig from the
// start, and a kubeconfig without a current context does not get one.
func TestSetupScriptKeepsChoices(t *testing.T) {
	p := newSetupPod(t)
	p.mustSetup(p.a, p.b)
	p.mustKube("config", "use-context", "ns")
	p.mustKube("config", "set-context", "ns", "--namespace=apps")
	p.mustKube("config", "set-context", "ns/b", "--namespace=gone")
	// What each kubectl command of the setup would find in the kubeconfig in place.
	log := filepath.Join(t.TempDir(), "log")
	path := p.shim(`"$real" config view --minify -o 'jsonpath={.current-context} {.contexts[0].context.namespace}{"\n"}' >> "$LOG" 2>&1
exec "$real" "$@"
`)
	if out, err := p.setup([]Cluster{p.a}, "LOG="+log, path); err != nil || out != "done" {
		t.Fatalf("setup: %v %s", err, out)
	}
	b, _ := os.ReadFile(log)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	for _, l := range append(lines, p.mustKube("config", "view", "--minify", "-o", "jsonpath={.current-context} {.contexts[0].context.namespace}")) {
		if l != "ns apps" {
			t.Errorf("a command during or after the setup would use %q, want ns apps", l)
		}
	}
	if contexts := p.mustKube("config", "get-contexts", "-o", "name"); strings.Contains(contexts, "ns/b") {
		t.Errorf("the namespace of a context that is gone brought it back: %s", contexts)
	}

	// Nor does a kubeconfig the user broke, which the setup replaces.
	if err := os.WriteFile(p.kubeconf, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.mustSetup(p.b)
	if out, err := p.kube("config", "current-context"); err == nil {
		t.Errorf("after a broken kubeconfig, the current context is %q", out)
	}

	p.mustKube("config", "use-context", "ns/b")
	p.mustKube("config", "unset", "current-context")
	p.mustSetup(p.b)
	if out, err := p.kube("config", "current-context"); err == nil {
		t.Errorf("no current context became %q", out)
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
		"PATH="+podPath(kubectl))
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
