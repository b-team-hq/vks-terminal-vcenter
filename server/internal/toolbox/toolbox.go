// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package toolbox runs each user's toolbox pod: a VKS Terminal toolbox image, in the service's own
// vSphere Namespace. The server creates it with its service account and gives it the user's
// tokens, on a memory-backed volume, and a kubeconfig that names them.
package toolbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
)

const (
	// Container is the toolbox pod's one container.
	Container = "toolbox"
	// State is the memory-backed volume that holds the user's tokens.
	State = "/var/lib/vks-terminal"
	// UserAnnotation names the user a toolbox pod belongs to.
	UserAnnotation = "vks-terminal-vcenter.b-team-hq.github.io/user"
	// podLabel is the app.kubernetes.io/name label of every toolbox pod.
	podLabel = "vks-terminal-vcenter-toolbox"
	// ReadyLine is what a VKS Terminal toolbox prints once it has started.
	ReadyLine  = "vks-terminal: ready"
	failedLine = "vks-terminal: install failed"
)

var unsafeChars = regexp.MustCompile(`[^a-z0-9]+`)

// PodName is the user's toolbox pod: a readable part of the name and a hash of it, so that names
// that read the same stay apart. At most 63 characters.
func PodName(user string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(user)))
	safe := strings.Trim(unsafeChars.ReplaceAllString(strings.ToLower(user), "-"), "-")
	if len(safe) > 45 {
		safe = strings.TrimRight(safe[:45], "-")
	}
	if safe == "" {
		safe = "user"
	}
	return "toolbox-" + safe + "-" + hex.EncodeToString(sum[:])[:8]
}

// ShellName names the user's shell under dtach in the pod.
func ShellName(user string) string {
	s := strings.Trim(regexp.MustCompile(`[^a-z0-9._-]+`).ReplaceAllString(strings.ToLower(user), "-"), ".-")
	if len(s) > 64 {
		s = s[:64]
	}
	if s == "" {
		s = "shell"
	}
	return s
}

// Pod is the toolbox pod for user, from image. Like VKS Terminal's, it runs as user 1000 with a
// read-only root filesystem and asks for no reserved resources (a vSphere Pod's requests are
// reservations). It gets no service account token: kubectl in it acts only as the user.
func Pod(name, user, image string) map[string]any {
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata": map[string]any{
			"name": name,
			"labels": map[string]string{
				"app.kubernetes.io/name":    podLabel,
				"app.kubernetes.io/part-of": "vks-terminal-vcenter",
			},
			"annotations": map[string]string{UserAnnotation: user},
		},
		"spec": map[string]any{
			"automountServiceAccountToken": false,
			"enableServiceLinks":           false,
			"restartPolicy":                "Always",
			"securityContext": map[string]any{
				"runAsUser": 1000, "runAsGroup": 1000, "fsGroup": 1000, "runAsNonRoot": true,
			},
			"containers": []any{map[string]any{
				"name":  Container,
				"image": image,
				"securityContext": map[string]any{
					"allowPrivilegeEscalation": false,
					"readOnlyRootFilesystem":   true,
					"capabilities":             map[string]any{"drop": []string{"ALL"}},
				},
				"resources": map[string]any{
					"requests": map[string]string{"cpu": "0", "memory": "0"},
					"limits":   map[string]string{"cpu": "2", "memory": "2Gi", "ephemeral-storage": "4Gi"},
				},
				"volumeMounts": []any{
					map[string]any{"name": "state", "mountPath": State},
					map[string]any{"name": "home", "mountPath": "/home/toolbox"},
					map[string]any{"name": "tmp", "mountPath": "/tmp"},
				},
			}},
			"volumes": []any{
				map[string]any{"name": "state", "emptyDir": map[string]any{"medium": "Memory", "sizeLimit": "16Mi"}},
				map[string]any{"name": "home", "emptyDir": map[string]any{"sizeLimit": "2Gi"}},
				map[string]any{"name": "tmp", "emptyDir": map[string]any{"sizeLimit": "1Gi"}},
			},
		},
	}
}

// ShellProgram is the toolbox image's command for the user's shell: vks-terminal-shell, from
// VKS Terminal's auth/cmd/vks-terminal-shell. Toolbox images from before it do not have it.
const ShellProgram = "/usr/local/bin/vks-terminal-shell"

// ShellCommand is the command for the user's shell, ROWS by COLS characters, as VKS Terminal's
// page runs it (its portal/src/app/pod-commands.ts). The shell runs under dtach, one per user, so it
// outlives the connection. The command sets the size itself, because a vSphere Pod's exec size
// messages do not work; returning to a shell, it ends the shell's earlier clients and redraws.
//
// With program (the pod has ShellProgram), the command is that program, with the shell's name and
// size as its arguments. Without it, it is the script that toolbox images from before it need.
func ShellCommand(shell string, rows, cols int, program bool) []string {
	if program {
		return []string{ShellProgram, shell, size(rows, 2), size(cols, 10)}
	}
	const dtach = `dtach -A "$s" -E -z -r winch bash -l`
	script := `d=/tmp/vks-terminal; s="$d/$1"; mkdir -p "$d"; ` +
		`if command -v dtach >/dev/null; then ` +
		`if command -v ps >/dev/null; then ps -eo pid=,ppid=,args= | while read -r pid ppid args; do ` +
		`if [ "$ppid" = 0 ]; then if [ "$args" = "dtach -A $s -E -z -r winch bash -l" ]; then kill "$pid"; fi; fi; ` +
		`done; fi; ` +
		`if [ -S "$s" ]; then if command -v setsid >/dev/null; then ` +
		`stty rows "$(($2 - 1))" cols "$3"; ` +
		`setsid -f sh -c 'sleep 0.5; stty rows "$1" cols "$2"' redraw "$2" "$3" >/dev/null 2>/dev/null; ` +
		`else stty rows "$2" cols "$3"; fi; else stty rows "$2" cols "$3"; fi; ` +
		`exec env TERM=xterm-256color ` + dtach + `; ` +
		`fi; ` +
		`stty rows "$2" cols "$3"; exec env TERM=xterm-256color bash -l`
	return []string{"sh", "-c", script, "vks-terminal", shell, size(rows, 2), size(cols, 10)}
}

func size(n, min int) string {
	if n < min {
		n = min
	}
	if n > 1000 {
		n = 1000
	}
	return strconv.Itoa(n)
}

// Endpoint is an API server and the user's token for it.
type Endpoint struct {
	Server string // https://host:port
	CA     []byte // PEM
	Token  string
}

// Cluster is a VKS cluster the user can reach.
type Cluster struct {
	Namespace, Name string
	Endpoint
	// KeepToken keeps the token the pod already has for the cluster (Token is empty): the cluster
	// could not be read this time, which does not mean that it is gone.
	KeepToken bool
}

// WithoutTokens is a copy of a without any token, for remembering what a pod was given.
func (a Access) WithoutTokens() Access {
	a.Supervisor.Token = ""
	a.Namespaces = append([]string(nil), a.Namespaces...)
	a.Clusters = append([]Cluster(nil), a.Clusters...)
	for i := range a.Clusters {
		a.Clusters[i].Token = ""
		a.Clusters[i].KeepToken = false
	}
	return a
}

// clusterFile is the start of the names of a cluster's files in State: cluster-<hash>, after the
// cluster's vSphere Namespace and name, so that a name always means the same cluster.
func clusterFile(namespace, name string) string {
	sum := sha256.Sum256([]byte(namespace + "/" + name))
	return "cluster-" + hex.EncodeToString(sum[:])[:16]
}

// Access is everything the user's kubeconfig names.
type Access struct {
	Supervisor Endpoint
	Namespaces []string
	Clusters   []Cluster
}

// File is a file the setup writes in the pod: Name is a file in State, or "kubeconfig". With Keep,
// the setup keeps the pod's file of that name as it is (and Data is empty).
type File struct {
	Name string
	Data []byte
	Keep bool
}

// Files are the files that give the pod the user's access: the tokens and CAs in State, and a
// kubeconfig that names them (it holds no token itself).
//
// Contexts: "supervisor" (the Supervisor, no namespace), one per vSphere Namespace, named after
// it, and one per VKS cluster, named <vSphere Namespace>/<cluster>. A cluster's files are named
// after it (clusterFile), not after its place in the list, so that a kubectl that reads the
// kubeconfig while the setup replaces it never pairs one cluster's address with another's token.
func Files(a Access) ([]File, error) {
	files := []File{
		{Name: "supervisor-token", Data: []byte(a.Supervisor.Token)},
		{Name: "supervisor-ca.crt", Data: a.Supervisor.CA},
	}
	type entry = map[string]any
	clusters := []entry{{"name": "supervisor", "cluster": entry{
		"server": a.Supervisor.Server, "certificate-authority": State + "/supervisor-ca.crt"}}}
	users := []entry{{"name": "supervisor", "user": entry{"tokenFile": State + "/supervisor-token"}}}
	contexts := []entry{{"name": "supervisor", "context": entry{"cluster": "supervisor", "user": "supervisor"}}}
	namespaces := append([]string(nil), a.Namespaces...)
	sort.Strings(namespaces)
	for _, ns := range namespaces {
		contexts = append(contexts, entry{"name": ns, "context": entry{"cluster": "supervisor", "user": "supervisor", "namespace": ns}})
	}
	cl := append([]Cluster(nil), a.Clusters...)
	sort.Slice(cl, func(i, j int) bool { return cl[i].Namespace+"/"+cl[i].Name < cl[j].Namespace+"/"+cl[j].Name })
	for _, c := range cl {
		name := c.Namespace + "/" + c.Name
		token, ca := clusterFile(c.Namespace, c.Name)+"-token", clusterFile(c.Namespace, c.Name)+"-ca.crt"
		if c.KeepToken {
			files = append(files, File{Name: token, Keep: true})
		} else {
			files = append(files, File{Name: token, Data: []byte(c.Token)})
		}
		files = append(files, File{Name: ca, Data: c.CA})
		clusters = append(clusters, entry{"name": name, "cluster": entry{"server": c.Server, "certificate-authority": State + "/" + ca}})
		users = append(users, entry{"name": name, "user": entry{"tokenFile": State + "/" + token}})
		contexts = append(contexts, entry{"name": name, "context": entry{"cluster": name, "user": name}})
	}
	current := "supervisor"
	if len(cl) == 1 {
		current = cl[0].Namespace + "/" + cl[0].Name
	}
	kc, err := json.MarshalIndent(entry{
		"apiVersion": "v1", "kind": "Config", "preferences": entry{},
		"clusters": clusters, "users": users, "contexts": contexts, "current-context": current,
	}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(files, File{Name: "kubeconfig", Data: append(kc, '\n')}), nil
}

// setupScript writes the files it reads on standard input: a count, then a name line and a data
// line for each, the data in base64, or "-" to keep the pod's file of that name. It writes each
// file whole (a new file, then a rename) in the order given, the kubeconfig last, and only then
// removes the tokens and CAs it was not given, so the kubeconfig never names a file that is not
// there. It reads exactly what it needs, as the exec cannot close stdin.
//
// The new kubeconfig takes over the user's choices from the one it replaces before it is renamed
// into place, so that a kubectl that runs meanwhile, or after a setup that was interrupted, finds
// either kubeconfig with those choices and never the new one with its defaults:
//   - the current context, even when the new kubeconfig no longer has it: kubectl then refuses to
//     run without --context ("context was not found") rather than send the user's next command to
//     whichever cluster the new kubeconfig would pick. No current context stays none. Only a pod
//     with no kubeconfig yet gets the new one's own current context.
//   - the namespace of each context that is still there.
//
// If a choice cannot be carried over, the setup fails and the old kubeconfig stays. If kubectl cannot
// read the old one at all (the user broke it), the new one takes its place with no current context.
//
// The toolbox image's vks-terminal-kubeconfig does this, and the rename (docs/toolbox.md in
// vks-terminal-toolbox): it holds kubectl's lock on the old kubeconfig meanwhile, so that a kubectl
// config command never writes the old one over the new, and reads the old one again if kubectx or
// kubens changed it. An image from before it has none, and a later one could drop its replace (exit
// status 2): there, and only there, choices and keep_choices below do the same with kubectl, without
// the lock. They can go once no supported toolbox image is that old.
//
// kubectl reads no kuberc here: its defaults (config view --minify) could hide the user's choices.
const setupScript = `set -eu
export KUBECTL_KUBERC=false
s=${VKS_TERMINAL_STATE:-` + State + `}
umask 077
tab=$(printf '\t')
nl='
'
read -r n
case $n in ''|*[!0-9]*) echo "bad file count" >&2; exit 1;; esac
# For a toolbox image without vks-terminal-kubeconfig.
# choices FILE: kubeconfig FILE's current context, then each context and its namespace.
choices() {
  kubectl --kubeconfig "$1" config view --minify=false 2>/dev/null \
    -o jsonpath='{.current-context}{"\n"}{range .contexts[*]}{.name}{"\t"}{.context.namespace}{"\n"}{end}'
}
# keep_choices OLD NEW: gives kubeconfig NEW the current context and the namespaces of OLD.
keep_choices() {
  old=$(choices "$1") || old=
  now=$(choices "$2")
  cur=${old%%"$nl"*}
  if [ -n "$cur" ]; then
    kubectl --kubeconfig "$2" config set -- current-context "$cur" >/dev/null
  else
    kubectl --kubeconfig "$2" config unset current-context >/dev/null
  fi
  while IFS=$tab read -r name ns; do
    [ -n "$name" ] && [ -n "$ns" ] || continue
    case $nl$now$nl in
      *"$nl$name$tab$ns$nl"*) ;;
      *"$nl$name$tab"*) kubectl --kubeconfig "$2" config set-context --namespace="$ns" -- "$name" >/dev/null;;
    esac
  done <<EOF
$old
EOF
}
# replace_kubeconfig OLD NEW: puts kubeconfig NEW in place of OLD, with the user's choices.
replace_kubeconfig() {
  if command -v vks-terminal-kubeconfig >/dev/null; then
    st=0
    vks-terminal-kubeconfig replace "$1" "$2" || st=$?
    if [ "$st" != 2 ]; then return "$st"; fi
  fi
  if command -v kubectl >/dev/null; then keep_choices "$1" "$2"; fi
  mv -f "$2" "$1"
}
given=' '
i=0
while [ "$i" -lt "$n" ]; do
  read -r name
  read -r data
  case $name in
    */*|*..*) echo "unexpected file $name" >&2; exit 1;;
    kubeconfig) f=$KUBECONFIG; mkdir -p "$(dirname "$f")";;
    supervisor-token|supervisor-ca.crt|cluster-*-token|cluster-*-ca.crt) f=$s/$name;;
    *) echo "unexpected file $name" >&2; exit 1;;
  esac
  if [ "$data" != - ]; then
    new=$f.new
    if [ "$name" = kubeconfig ]; then
      # A name of this setup's own: what an interrupted one left behind is never built upon.
      rm -f "$f.new" "$f.new."*
      new=$f.new.$$
    fi
    printf '%s' "$data" | base64 -d > "$new"
    if [ "$name" = kubeconfig ] && [ -s "$f" ]; then
      replace_kubeconfig "$f" "$new"
    else
      mv -f "$new" "$f"
    fi
  elif [ "$name" = kubeconfig ]; then
    echo "the kubeconfig cannot be kept" >&2; exit 1
  fi
  given="$given$name "
  i=$((i + 1))
done
for f in "$s"/supervisor-* "$s"/cluster-*; do
  [ -e "$f" ] || continue
  case $given in *" ${f##*/} "*) ;; *) rm -f "$f";; esac
done
echo done
`

// SetupInput is what the setup script reads.
func SetupInput(files []File) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%d\n", len(files))
	for _, f := range files {
		b.WriteString(f.Name)
		b.WriteByte('\n')
		if f.Keep {
			b.WriteString("-")
		} else {
			b.WriteString(base64.StdEncoding.EncodeToString(f.Data))
		}
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// Manager creates, sets up and deletes toolbox pods in one vSphere Namespace.
type Manager struct {
	Kube      *kube.Client
	Namespace string
	Image     string
	// Ready is how long a new pod may take to start (pulling the image, the first time).
	Ready time.Duration
	// Version is the server's version, for a message about a toolbox image it cannot run.
	Version string

	shellsMu sync.Mutex
	shells   map[string]bool // whether each pod, by UID, has ShellProgram
}

// PodInfo is a user's toolbox pod.
type PodInfo struct {
	Name string
	UID  string
	// Outdated: the pod runs another image than the Manager's, as it was made before the image
	// changed (an upgrade). It is kept, with the user's files and shells, until the user deletes
	// it, but gets no tokens: Setup refuses it.
	Outdated bool
}

type pod struct {
	Metadata struct {
		UID               string            `json:"uid"`
		Annotations       map[string]string `json:"annotations"`
		DeletionTimestamp *string           `json:"deletionTimestamp"`
	} `json:"metadata"`
	Spec struct {
		Containers []struct {
			Image string `json:"image"`
		} `json:"containers"`
	} `json:"spec"`
	Status struct {
		Phase             string `json:"phase"`
		Reason            string `json:"reason"`
		Message           string `json:"message"`
		ContainerStatuses []struct {
			Ready   bool   `json:"ready"`
			ImageID string `json:"imageID"`
			State   struct {
				Waiting *struct {
					Reason  string `json:"reason"`
					Message string `json:"message"`
				} `json:"waiting"`
			} `json:"state"`
		} `json:"containerStatuses"`
	} `json:"status"`
}

// path is the pods collection, or one pod.
func (m *Manager) path(name string) string {
	p := "/api/v1/namespaces/" + url.PathEscape(m.Namespace) + "/pods"
	if name != "" {
		p += "/" + url.PathEscape(name)
	}
	return p
}

func (m *Manager) get(ctx context.Context, name string) (*pod, error) {
	var p pod
	if err := m.Kube.Do(ctx, "GET", m.path(name), nil, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// Ensure returns the user's running toolbox pod, creating it if need be. A pod that has stopped
// (whose files and shells are gone already) is replaced. A pod that runs another image is not:
// replacing it would end the user's shells and delete their files without asking, so it is kept,
// and PodInfo.Outdated says so. progress receives notes for the user.
func (m *Manager) Ensure(ctx context.Context, user string, progress func(string)) (PodInfo, error) {
	name := PodName(user)
	p, err := m.mine(ctx, user)
	if err != nil {
		return PodInfo{}, err
	}
	if p != nil && (p.Status.Phase == "Failed" || p.Status.Phase == "Succeeded" || len(p.Spec.Containers) != 1 ||
		(!outdated(p, m.Image) && !m.runsImage(p))) {
		progress(fmt.Sprintf("Replacing your toolbox pod %s (%s).", name, describe(p)))
		if err := m.deleteAndWait(ctx, name); err != nil {
			return PodInfo{}, err
		}
		p = nil
	}
	if p != nil && p.Metadata.DeletionTimestamp != nil {
		progress("Your toolbox pod is being deleted; waiting for it to go.")
		if err := m.waitGone(ctx, name); err != nil {
			return PodInfo{}, err
		}
		p = nil
	}
	if p == nil {
		progress(fmt.Sprintf("Creating your toolbox pod %s (image %s).", name, m.Image))
		err := m.Kube.Do(ctx, "POST", m.path(""), Pod(name, user, m.Image), nil)
		if err != nil && !kube.IsConflict(err) {
			return PodInfo{}, fmt.Errorf("creating pod %s: %w", name, err)
		}
	}
	return m.waitReady(ctx, name, progress)
}

// outdated says whether p was made for another image than image: before an upgrade, or a change
// of --toolbox-image. Such a pod is kept, with the user's files and shells, but given no tokens
// (Setup refuses it, as runsImage does): the user deletes it to move to the current image.
func outdated(p *pod, image string) bool {
	return len(p.Spec.Containers) == 1 && p.Spec.Containers[0].Image != image
}

// runsImage says whether p has one container, of the configured image, and, where the pod reports
// the digest it ran, that it is the configured image's digest. A vSphere Pod reports none (its
// imageID reads like vks-terminal-5345aed...-v28253, on VCF 9.1), so there only the spec counts.
func (m *Manager) runsImage(p *pod) bool {
	if len(p.Spec.Containers) != 1 || p.Spec.Containers[0].Image != m.Image {
		return false
	}
	want := digestOf(m.Image)
	for _, c := range p.Status.ContainerStatuses {
		if ran := digestOf(c.ImageID); want != "" && ran != "" && ran != want {
			return false
		}
	}
	return true
}

var digest = regexp.MustCompile(`@(sha256:[0-9a-f]{64})$`)

// digestOf is the sha256 digest an image reference (or a container status's imageID) names, or "".
func digestOf(ref string) string {
	if m := digest.FindStringSubmatch(ref); m != nil {
		return m[1]
	}
	return ""
}

func describe(p *pod) string {
	if p.Status.Phase == "Failed" || p.Status.Phase == "Succeeded" {
		return "it has stopped"
	}
	return "it is not a toolbox pod this server knows"
}

func (m *Manager) waitReady(ctx context.Context, name string, progress func(string)) (PodInfo, error) {
	limit := m.Ready
	if limit == 0 {
		limit = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	last := ""
	for {
		p, err := m.get(ctx, name)
		if err != nil {
			if ctx.Err() != nil {
				return PodInfo{}, fmt.Errorf("toolbox pod %s is not ready after %s", name, limit)
			}
			return PodInfo{}, fmt.Errorf("reading pod %s: %w", name, err)
		}
		state := p.Status.Phase
		for _, c := range p.Status.ContainerStatuses {
			if w := c.State.Waiting; w != nil && w.Reason != "" {
				state += ", " + w.Reason
				if w.Reason == "ErrImagePull" || w.Reason == "ImagePullBackOff" || w.Reason == "InvalidImageName" {
					return PodInfo{}, fmt.Errorf("toolbox pod %s cannot pull image %s: %s", name, m.Image, w.Message)
				}
			}
		}
		if state != last {
			progress("Pod " + name + ": " + state)
			last = state
		}
		if p.Status.Phase == "Running" {
			log, err := m.Kube.Raw(ctx, "GET", fmt.Sprintf("%s/log?container=%s&tailLines=%d", m.path(name), Container, logTail), nil)
			if err == nil && bytes.Contains(log, []byte(failedLine)) {
				return PodInfo{}, fmt.Errorf("toolbox pod %s did not start: %s", name, lastLines(log, 3))
			}
			if err == nil && bytes.Contains(log, []byte(ReadyLine)) {
				// If the whole log is needed and cannot be read, the next round tries again.
				if contract, err := m.contract(ctx, name, log); err == nil {
					return m.ready(p, name, contract)
				}
			}
		}
		if p.Status.Phase == "Failed" {
			return PodInfo{}, fmt.Errorf("toolbox pod %s failed: %s %s", name, p.Status.Reason, p.Status.Message)
		}
		select {
		case <-ctx.Done():
			return PodInfo{}, fmt.Errorf("toolbox pod %s is not ready after %s (%s)", name, limit, state)
		case <-time.After(2 * time.Second):
		}
	}
}

// ready is the answer for pod p, whose toolbox says that it is ready and names contract. A toolbox
// of a contract this server does not know gets no tokens and no shell, whichever image the pod
// was made for.
func (m *Manager) ready(p *pod, name string, contract int) (PodInfo, error) {
	if why := contractMismatch(contract, OldestContract, NewestContract, m.Version); why != "" {
		if outdated(p, m.Image) {
			why += " This pod was made before the toolbox image changed: Sign out and delete toolbox, then sign in again, to move to the current image."
		}
		return PodInfo{}, fmt.Errorf("toolbox pod %s cannot be used: %s", name, why)
	}
	if outdated(p, m.Image) {
		return PodInfo{Name: name, UID: p.Metadata.UID, Outdated: true}, nil
	}
	if !m.runsImage(p) {
		return PodInfo{}, fmt.Errorf("toolbox pod %s does not run image %s", name, m.Image)
	}
	return PodInfo{Name: name, UID: p.Metadata.UID}, nil
}

func lastLines(b []byte, n int) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " / ")
}

// mine returns the user's toolbox pod, or nil if there is none. A pod of that name that belongs to
// someone else is an error.
func (m *Manager) mine(ctx context.Context, user string) (*pod, error) {
	name := PodName(user)
	p, err := m.get(ctx, name)
	switch {
	case kube.IsNotFound(err):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("reading pod %s: %w", name, err)
	case !strings.EqualFold(p.Metadata.Annotations[UserAnnotation], user):
		return nil, fmt.Errorf("pod %s exists but is not your toolbox; ask an administrator to delete it", name)
	}
	return p, nil
}

// stuckAfter is how long a pod may take to go once deleted before Remove says it is stuck.
const stuckAfter = 5 * time.Minute

// wipeTimeout bounds Remove's wipe, so that a pod that does not answer holds up its deletion only
// briefly.
const wipeTimeout = 10 * time.Second

// RemoveError says the user's toolbox pod could not be deleted, or is taking too long to go.
// Wiped says whether its tokens were removed all the same.
type RemoveError struct {
	Err   error
	Wiped bool
}

func (e *RemoveError) Error() string { return e.Err.Error() }
func (e *RemoveError) Unwrap() error { return e.Err }

// Remove deletes the user's toolbox pod, if there is one, with its files, shell and programs.
// If the pod runs, it first removes the tokens from it (the setup with no files), so that a pod
// slow to go holds none; that is best-effort, and the deletion follows whatever it gives. The
// deletion names the pod's UID, so it can only delete the pod that was read, never one made again
// under the same name since. A pod already being deleted is left to go, unless it has been going
// for longer than stuckAfter. Errors are *RemoveError.
func (m *Manager) Remove(ctx context.Context, user string) error {
	name := PodName(user)
	p, err := m.mine(ctx, user)
	if err != nil {
		return &RemoveError{Err: err}
	}
	if p == nil {
		return nil
	}
	if dt := p.Metadata.DeletionTimestamp; dt != nil {
		if t, err := time.Parse(time.RFC3339, *dt); err == nil && time.Since(t) > stuckAfter {
			return &RemoveError{Err: fmt.Errorf("pod %s has been deleting since %s", name, *dt)}
		}
		return nil
	}
	wiped, wipeErr := true, error(nil)
	switch p.Status.Phase {
	case "Running":
		wctx, cancel := context.WithTimeout(ctx, wipeTimeout)
		wipeErr = m.Setup(wctx, PodInfo{Name: name}, nil)
		cancel()
		wiped = wipeErr == nil
	case "Unknown":
		wiped = false // its host is not answering: it may hold them
	}
	opts := map[string]any{"apiVersion": "v1", "kind": "DeleteOptions",
		"preconditions": map[string]string{"uid": p.Metadata.UID}}
	err = m.Kube.Do(ctx, "DELETE", m.path(name), opts, nil)
	switch {
	case err == nil || kube.IsNotFound(err):
		return nil
	case kube.IsConflict(err):
		err = fmt.Errorf("pod %s was replaced while it was being deleted", name)
	default:
		err = fmt.Errorf("deleting pod %s: %w", name, err)
	}
	if wipeErr != nil {
		err = fmt.Errorf("%w (removing its tokens failed too: %v)", err, wipeErr)
	}
	return &RemoveError{Err: err, Wiped: wiped}
}

// Users are the users who have a toolbox pod, by its annotation.
func (m *Manager) Users(ctx context.Context) ([]string, error) {
	var list struct {
		Items []pod `json:"items"`
	}
	sel := url.QueryEscape("app.kubernetes.io/name=" + podLabel)
	if err := m.Kube.Do(ctx, "GET", m.path("")+"?labelSelector="+sel, nil, &list); err != nil {
		return nil, fmt.Errorf("listing the toolbox pods: %w", err)
	}
	var users []string
	for _, p := range list.Items {
		if u := p.Metadata.Annotations[UserAnnotation]; u != "" {
			users = append(users, u)
		}
	}
	sort.Strings(users)
	return users, nil
}

func (m *Manager) deleteAndWait(ctx context.Context, name string) error {
	if err := m.Kube.Do(ctx, "DELETE", m.path(name), nil, nil); err != nil && !kube.IsNotFound(err) {
		return fmt.Errorf("deleting pod %s: %w", name, err)
	}
	return m.waitGone(ctx, name)
}

func (m *Manager) waitGone(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	for {
		_, err := m.get(ctx, name)
		if kube.IsNotFound(err) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("pod %s is still being deleted after 5 minutes", name)
		case <-time.After(2 * time.Second):
		}
	}
}

// Setup writes files into the pod. With the pod's UID, as Ensure returned it, it first checks the
// pod of that name is still that pod and runs the configured image, so a pod made again under the
// same name in the meantime gets no tokens. (Remove's wipe, which writes none, passes no UID.)
func (m *Manager) Setup(ctx context.Context, pi PodInfo, files []File) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	name := pi.Name
	if pi.UID != "" {
		p, err := m.get(ctx, name)
		if err != nil {
			return fmt.Errorf("reading pod %s: %w", name, err)
		}
		if p.Metadata.UID != pi.UID || p.Metadata.DeletionTimestamp != nil || !m.runsImage(p) {
			return fmt.Errorf("toolbox pod %s was replaced since it was checked; connect again", name)
		}
	}
	conn, err := m.Kube.Exec(ctx, m.Namespace, name, Container, []string{"sh", "-c", setupScript}, false)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if err := websocket.Message.Send(conn, append([]byte{kube.Stdin}, SetupInput(files)...)); err != nil {
		return fmt.Errorf("setting up pod %s: %w", name, err)
	}
	var stderr bytes.Buffer
	for {
		var msg []byte
		if err := websocket.Message.Receive(conn, &msg); err != nil {
			return fmt.Errorf("setting up pod %s: the connection ended before the setup did (%s)", name, strings.TrimSpace(stderr.String()))
		}
		if len(msg) == 0 {
			continue
		}
		switch msg[0] {
		case kube.Stderr:
			if stderr.Len() < 4096 {
				stderr.Write(msg[1:])
			}
		case kube.Status:
			if err := kube.ExecStatus(msg[1:]); err != nil {
				return fmt.Errorf("setting up pod %s: %s %s", name, err, strings.TrimSpace(stderr.String()))
			}
			return nil
		}
	}
}

// Shell opens the user's shell in the pod, ROWS by COLS characters.
func (m *Manager) Shell(ctx context.Context, user string, pi PodInfo, rows, cols int) (*websocket.Conn, error) {
	return m.Kube.Exec(ctx, m.Namespace, pi.Name, Container, ShellCommand(ShellName(user), rows, cols, m.hasShell(ctx, pi)), true)
}

// hasShell says whether the pod has ShellProgram, asking it once (by UID): the program prints
// "vks-terminal-shell VERSION" for --version, and the exec fails in a pod without it. If the
// question gets no answer, the answer is no, this time only: the script works in every pod.
func (m *Manager) hasShell(ctx context.Context, pi PodInfo) bool {
	if pi.UID == "" {
		return false
	}
	m.shellsMu.Lock()
	has, known := m.shells[pi.UID]
	m.shellsMu.Unlock()
	if known {
		return has
	}
	has, err := m.checkShell(ctx, pi.Name)
	if err != nil {
		log.Printf("pod %s: whether it has %s: %v", pi.Name, ShellProgram, err)
		return false
	}
	m.shellsMu.Lock()
	defer m.shellsMu.Unlock()
	if m.shells == nil || len(m.shells) >= 10000 {
		m.shells = map[string]bool{}
	}
	m.shells[pi.UID] = has
	return has
}

func (m *Manager) checkShell(ctx context.Context, name string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := m.Kube.Exec(ctx, m.Namespace, name, Container, []string{ShellProgram, "--version"}, false)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	var out bytes.Buffer
	for {
		var msg []byte
		if err := websocket.Message.Receive(conn, &msg); err != nil {
			return false, fmt.Errorf("the connection ended without an answer: %w", err)
		}
		if len(msg) == 0 {
			continue
		}
		switch msg[0] {
		case kube.Stdout:
			if out.Len() < 4096 {
				out.Write(msg[1:])
			}
		case kube.Status:
			// The program failed, or is not there: the exec's status says which, in words that
			// depend on the container runtime, so either is a no.
			if kube.ExecStatus(msg[1:]) != nil {
				return false, nil
			}
			return strings.HasPrefix(out.String(), "vks-terminal-shell "), nil
		}
	}
}
