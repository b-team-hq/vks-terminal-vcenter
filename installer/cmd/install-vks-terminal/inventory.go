// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/doc"
)

// --- What is there: the inventory --status shows and --remove checks -------------------------------

// The types of object VKS Terminal for vCenter makes in its vSphere Namespace: its package's, those
// Kubernetes makes for them, and its server's. A sweep that cannot list one of them cannot say that
// nothing of VKS Terminal is left.
var productTypes = []string{
	"pods", "secrets", "configmaps", "services", "serviceaccounts", "endpoints", "deployments.apps", "replicasets.apps",
	"endpointslices.discovery.k8s.io", "roles.rbac.authorization.k8s.io", "rolebindings.rbac.authorization.k8s.io",
}

// The names and labels VKS Terminal for vCenter's objects have.
const (
	serviceName  = "vks-terminal-vcenter"
	toolboxName  = "vks-terminal-vcenter-toolbox"
	toolboxQuery = "?labelSelector=app.kubernetes.io%2Fname%3D" + toolboxName
)

// ours is whether an object of that name and those labels is VKS Terminal for vCenter's.
func ours(name string, labels map[string]any) bool {
	label := func(key string) string { s, _ := labels[key].(string); return s }
	return label("app.kubernetes.io/part-of") == serviceName ||
		label("app.kubernetes.io/name") == serviceName || label("app.kubernetes.io/name") == toolboxName ||
		label("kubernetes.io/service-name") == serviceName ||
		name == serviceName || strings.HasPrefix(name, serviceName+"-") || strings.HasPrefix(name, serviceName+".")
}

// The types of the objects vCenter makes in the service's vSphere Namespace, one for each version of
// the service it has: the package, as the Supervisor reads it. They are vCenter's to delete, and go
// with the vSphere Namespace; the Supervisor does not let the vSphere administrator delete them.
var vcenterTypes = []string{"packages.data.packaging.carvel.dev", "packagemetadatas.data.packaging.carvel.dev"}

// vcenters is whether an object of that type and name is one vCenter made for the service.
func vcenters(kind, name string) bool {
	return slices.Contains(vcenterTypes, kind) && (name == serviceID || strings.HasPrefix(name, serviceID+"."))
}

// unchecked is a type that a sweep could not list, or every type of a group, and why.
type unchecked struct {
	kind  string // a type, as deployments.apps, or a group, as apps
	group bool
	why   string
}

func (u unchecked) String() string {
	if u.group {
		return "every type in " + u.kind + ": " + u.why
	}
	return u.kind + ": " + u.why
}

// product is whether VKS Terminal makes objects of the type, or of a type in the group.
func (u unchecked) product() bool {
	if !u.group {
		return slices.Contains(productTypes, u.kind)
	}
	return slices.ContainsFunc(productTypes, func(t string) bool { return strings.HasSuffix(t, "."+u.kind) })
}

// inventory is what a sweep found in the service's vSphere Namespace. Objects are TYPE/NAME, where
// TYPE is a core type (pods), or a type and its API group (deployments.apps).
type inventory struct {
	ours      []string          // VKS Terminal for vCenter's: by its labels, or by its name
	vcenters  []string          // what vCenter made for the service, and deletes itself
	theirs    []string          // anything else: the Supervisor's own, or someone else's
	unchecked []unchecked       // what could not be listed
	types     map[string]string // the API path of each type, for objectPath
}

// sweep is every object in ns, of every type the Supervisor's Kubernetes API can list there, but
// events (a record of what happened, which expires on its own). It fails, with why, if the API
// does not say which types it has.
func (in *installer) sweep(ctx context.Context, ns string) (*inventory, error) {
	found := &inventory{types: map[string]string{}}
	groups, ok := in.kube.Get(ctx, "/apis")
	if !ok || len(groups.Body) == 0 {
		return nil, fmt.Errorf("the Supervisor's API groups: %s", groups.Why())
	}
	versions := []string{"v1"}
	list, _ := doc.Parse(groups.Body)
	for _, group := range doc.List(doc.At(list, "groups")) {
		if gv := doc.Text(doc.At(group, "preferredVersion", "groupVersion")); gv != "" {
			versions = append(versions, gv)
		}
	}
	for _, gv := range versions {
		base, group, suffix := "/api/v1", "", ""
		if gv != "v1" {
			group, _, _ = strings.Cut(gv, "/")
			base, suffix = "/apis/"+gv, "."+group
		}
		resources := in.kube.Call(ctx, http.MethodGet, base)
		if !resources.OK() {
			if gv == "v1" {
				return nil, fmt.Errorf("the Supervisor's core API: %s", resources.Why())
			}
			found.unchecked = append(found.unchecked, unchecked{group, true, resources.Why()})
			continue
		}
		list, _ := doc.Parse(resources.Body)
		for _, resource := range doc.List(doc.At(list, "resources")) {
			name := doc.Text(doc.At(resource, "name"))
			namespaced, _ := doc.At(resource, "namespaced").(bool)
			if name == "" || !namespaced || strings.Contains(name, "/") || !slices.Contains(doc.List(doc.At(resource, "verbs")), any("list")) {
				continue
			}
			kind := name + suffix
			if kind == "events" || kind == "events.events.k8s.io" {
				continue
			}
			if _, known := found.types[kind]; !known {
				found.types[kind] = base
			}
			objects := in.kube.Call(ctx, http.MethodGet, base+"/namespaces/"+ns+"/"+name)
			switch {
			case objects.OK():
				list, _ := doc.Parse(objects.Body)
				for _, item := range doc.List(doc.At(list, "items")) {
					object := doc.Text(doc.At(item, "metadata", "name"))
					if object == "" {
						continue
					}
					labels, _ := doc.At(item, "metadata", "labels").(map[string]any)
					switch {
					case vcenters(kind, object):
						found.vcenters = append(found.vcenters, kind+"/"+object)
					case ours(object, labels):
						found.ours = append(found.ours, kind+"/"+object)
					default:
						found.theirs = append(found.theirs, kind+"/"+object)
					}
				}
			case objects.Code == http.StatusNotFound: // the namespace is gone, or the type with it
			default:
				found.unchecked = append(found.unchecked, unchecked{kind, false, objects.Why()})
			}
		}
	}
	return found, nil
}

// report is where what is there is shown: the console, for an install's check, or --status's
// lines on standard output.
type report interface {
	Info(format string, a ...any)
	Note(format string, a ...any)
}

// shown writes what a run shows as the console does: a line that says something, and lines under
// it. --status writes its report to standard output with it.
type shown struct{ out io.Writer }

func (to shown) Info(format string, a ...any) { fmt.Fprintf(to.out, "==> "+format+"\n", a...) }
func (to shown) Note(format string, a ...any) { fmt.Fprintf(to.out, "    "+format+"\n", a...) }

// show says what a sweep of ns found.
func (in *installer) show(to report, ns string, found *inventory) {
	if len(found.ours) > 0 {
		to.Note("%s's objects in %s:", product, ns)
		for _, object := range found.ours {
			to.Note("  %s", object)
		}
	} else {
		to.Note("No object of %s in %s", product, ns)
	}
	if len(found.vcenters) > 0 {
		to.Note("%s", vcentersHeading(ns))
		for _, object := range found.vcenters {
			to.Note("  %s", object)
		}
	}
	if len(found.theirs) > 0 {
		to.Note("Other objects in %s (the Supervisor's, or someone else's; never deleted here):", ns)
		for _, object := range found.theirs {
			to.Note("  %s", object)
		}
	}
	if len(found.unchecked) > 0 {
		to.Note("Types that could not be listed in %s, so not checked:", ns)
		for _, u := range found.unchecked {
			to.Note("  %s", u)
		}
	}
}

// vcentersHeading is the line above the objects in ns that vCenter made for the service.
func vcentersHeading(ns string) string {
	return fmt.Sprintf("vCenter's own objects for the service in %s (one for each version vCenter has; only vCenter deletes them):", ns)
}

// What the Supervisor says of a vSphere Namespace.
type namespaceState int

const (
	namespaceThere   namespaceState = iota // there, and not being deleted
	namespaceGoing                         // there, and being deleted
	namespaceGone                          // not there
	namespaceUnknown                       // the Supervisor did not say
)

// namespaceNow is what the Supervisor says of ns now; why is why it did not say. If it does not
// let this user read the vSphere Namespace by its name, the list that found it says as much.
func (in *installer) namespaceNow(ctx context.Context, ns string) (state namespaceState, why string) {
	stateOf := func(namespace any) namespaceState {
		if doc.Text(doc.At(namespace, "metadata", "deletionTimestamp")) != "" || doc.Text(doc.At(namespace, "status", "phase")) == "Terminating" {
			return namespaceGoing
		}
		return namespaceThere
	}
	answer := in.kube.Call(ctx, http.MethodGet, "/api/v1/namespaces/"+ns)
	value, ok := doc.Parse(answer.Body)
	switch {
	case answer.Code == http.StatusNotFound:
		return namespaceGone, ""
	case answer.OK() && ok && doc.Text(doc.At(value, "metadata", "name")) == ns:
		return stateOf(value), ""
	}
	labelled := in.kube.Call(ctx, http.MethodGet, labelledNamespaces)
	list, ok := doc.Parse(labelled.Body)
	if _, isList := doc.At(list, "items").([]any); !labelled.OK() || !ok || !isList {
		return namespaceUnknown, answer.Why()
	}
	for _, item := range doc.List(doc.At(list, "items")) {
		if doc.Text(doc.At(item, "metadata", "name")) == ns {
			return stateOf(item), ""
		}
	}
	return namespaceGone, ""
}

// How long --remove waits for the Supervisor to start deleting the service's vSphere Namespace
// once the service is uninstalled, and then to finish: tries, 5 seconds apart.
const (
	namespaceStartTries = 12
	namespaceEndTries   = 120
)

// namespaceAfterUninstall is what becomes of the service's vSphere Namespace. A Supervisor deletes
// it, with everything in it, once the service is uninstalled: it starts a while after vCenter says
// that the service is gone, and takes a minute or more. Until it has finished, what is in the
// vSphere Namespace says nothing about what will be left. So this waits: a minute for the deletion
// to start, if uninstalled says that this run uninstalled the service, and ten for it to end.
func (in *installer) namespaceAfterUninstall(ctx context.Context, ns string, uninstalled bool) (state namespaceState, why string) {
	said := false
	for start, end := 0, 0; ; {
		state, why = in.namespaceNow(ctx, ns)
		switch {
		case state == namespaceThere && uninstalled && start < namespaceStartTries:
			start++
		case state == namespaceGoing && end < namespaceEndTries:
			end++
		default:
			return state, why
		}
		if !said {
			in.con.Info("Waiting for the Supervisor to delete the service's vSphere Namespace, %s", ns)
			said = true
		}
		in.wait(5 * time.Second)
	}
}

// objectPath is the path of TYPE/NAME in ns, in the Supervisor's Kubernetes API. The version of a
// type with a group is the one the last sweep found.
func objectPath(types map[string]string, ns, object string) string {
	kind, name, _ := strings.Cut(object, "/")
	resource, group, grouped := strings.Cut(kind, ".")
	base := "/api/v1"
	if grouped {
		if base = types[kind]; base == "" {
			base = "/apis/" + group + "/unknown"
		}
	}
	return base + "/namespaces/" + ns + "/" + resource + "/" + url.PathEscape(name)
}

// toolboxes is the toolbox pods in ns, each as pods/NAME. ok is false if the Supervisor did not
// say; why then says why.
func (in *installer) toolboxes(ctx context.Context, ns string) (pods []string, why string, unsure, ok bool) {
	answer, ok := in.kube.Get(ctx, "/api/v1/namespaces/"+ns+"/pods"+toolboxQuery)
	if !ok {
		return nil, answer.Why(), answer.Unsure(), false
	}
	list, _ := doc.Parse(answer.Body)
	for _, item := range doc.List(doc.At(list, "items")) {
		if name, _ := doc.At(item, "metadata", "name").(string); name != "" {
			pods = append(pods, "pods/"+name)
		}
	}
	return pods, "", false, true
}

// deleteObjects deletes the toolbox pods in ns and the objects named, and waits until they are
// gone: five minutes at most, and not at all for what the Supervisor refuses. Only a 404 says that
// an object is gone. It gives what is left, a line for each with the reason; nothing once
// everything is gone.
func (in *installer) deleteObjects(ctx context.Context, ns string, types map[string]string, objects ...string) (left []string) {
	for try := 1; ; try++ {
		left = nil
		waiting := false
		pods, why, unsure, ok := in.toolboxes(ctx, ns)
		if !ok {
			left = append(left, "the toolbox pods, which could not be listed: "+why)
			waiting = unsure
		}
		var seen []string
		for _, object := range append(pods, objects...) {
			if object == "" || slices.Contains(seen, object) {
				continue
			}
			seen = append(seen, object)
			answer := in.kube.Call(ctx, http.MethodDelete, objectPath(types, ns, object))
			switch {
			case answer.Code == http.StatusNotFound:
			case answer.OK():
				left = append(left, object+": still being deleted")
				waiting = true
			case answer.Unsure():
				left = append(left, object+": "+answer.Why())
				waiting = true
			default:
				left = append(left, object+": "+answer.Why())
			}
		}
		if !waiting || try == 60 || ctx.Err() != nil {
			return left
		}
		in.wait(5 * time.Second)
	}
}

// The vSphere Namespaces that the Supervisor labels as the service's, with the first part of its ID.
const labelledNamespaces = "/api/v1/namespaces?labelSelector=appplatform.vmware.com%2FserviceId%3D" + serviceName

var namespaceLine = regexp.MustCompile(`^namespace: *"?([a-z0-9-]*)"? *$`)

// serviceNamespace is the service's vSphere Namespace. vCenter's record of the installed service
// names it, and the Supervisor labels it with the service's ID; with the service no longer
// installed, the one labelled namespace. It is empty if there is none; it fails if the two
// disagree, or several are labelled, rather than guess at a namespace that someone else could have
// named.
func (in *installer) serviceNamespace(ctx context.Context) (string, error) {
	var named []string
	record, err := in.vc.API(ctx, http.MethodGet, in.servicePath(), nil)
	if err != nil {
		return "", err
	}
	if record.OK() {
		value, _ := doc.Parse(record.Body)
		config, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(doc.Text(doc.At(value, "yaml_service_config"))), ""))
		if err != nil {
			config = nil
		}
		for _, line := range strings.Split(string(config), "\n") {
			if found := namespaceLine.FindStringSubmatch(line); found != nil {
				named = append(named, found[1])
			}
		}
	}
	answer, ok := in.kube.Get(ctx, labelledNamespaces)
	if !ok {
		return "", fmt.Errorf("could not list the service's vSphere Namespaces on the Supervisor: %s", answer.Why())
	}
	var labelled []string
	list, _ := doc.Parse(answer.Body)
	for _, item := range doc.List(doc.At(list, "items")) {
		if name := doc.Text(doc.At(item, "metadata", "name")); strings.HasPrefix(name, namespacePrefix) {
			labelled = append(labelled, name)
		}
	}
	if name := strings.Join(named, "\n"); name != "" {
		if !slices.Contains(labelled, name) {
			return "", fmt.Errorf("vCenter says the service runs in %s, but the Supervisor does not label it as the service's", name)
		}
		return name, nil
	}
	if len(labelled) > 1 {
		return "", fmt.Errorf("several vSphere Namespaces are labelled as the service's (%s), and vCenter names none", strings.Join(labelled, " "))
	}
	return strings.Join(labelled, ""), nil
}

// errNothingChanged is the answer no to a question.
var errNothingChanged = errors.New("nothing changed")
