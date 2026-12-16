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
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/vsphere"
)

// --- What is there: the inventory --status shows and --remove checks -------------------------------

// The types of object VKS Terminal for vCenter makes in its vSphere Namespace: its package's, those
// Kubernetes makes for them, and its server's. A sweep that cannot list one of them cannot say that
// nothing of VKS Terminal is left.
var productTypes = []string{
	"pods", "secrets", "configmaps", "services", "serviceaccounts", "endpoints", "deployments.apps", "replicasets.apps",
	"endpointslices.discovery.k8s.io", "roles.rbac.authorization.k8s.io", "rolebindings.rbac.authorization.k8s.io",
}

// The names, labels and annotation VKS Terminal for vCenter's objects have.
const (
	serviceName    = "vks-terminal-vcenter"
	toolboxName    = "vks-terminal-vcenter-toolbox"
	toolboxQuery   = "?labelSelector=app.kubernetes.io%2Fname%3D" + toolboxName
	nameLabel      = "app.kubernetes.io/name"
	partOfLabel    = "app.kubernetes.io/part-of"
	userAnnotation = "vks-terminal-vcenter.b-team-hq.github.io/user" // on a toolbox pod: whose it is
)

// object is an object in the service's vSphere Namespace, as the Supervisor gave it. Its type is a
// core type (pods), or a type and its API group (deployments.apps).
type object struct {
	kind, name          string
	uid                 string // what tells it from another object of its name; a delete names it
	labels, annotations map[string]any
	owners              []reference
}

// reference is what an object says made it: an owner reference. Its kind is as Kubernetes writes
// it there: Deployment.
type reference struct{ kind, name, uid string }

// String is the object as TYPE/NAME.
func (o object) String() string { return o.kind + "/" + o.name }

func (o object) label(key string) string { return doc.Text(o.labels[key]) }

// objectOf is the object that item, of a list of that type, describes. ok is false if it has no
// name: it is then not an object this installer can show or tell from another.
func objectOf(kind string, item any) (o object, ok bool) {
	o = object{kind: kind, name: doc.Text(doc.At(item, "metadata", "name")), uid: doc.Text(doc.At(item, "metadata", "uid"))}
	if _, isObject := item.(map[string]any); !isObject || o.name == "" {
		return o, false
	}
	o.labels, _ = doc.At(item, "metadata", "labels").(map[string]any)
	o.annotations, _ = doc.At(item, "metadata", "annotations").(map[string]any)
	for _, owner := range doc.List(doc.At(item, "metadata", "ownerReferences")) {
		o.owners = append(o.owners, reference{doc.Text(doc.At(owner, "kind")), doc.Text(doc.At(owner, "name")), doc.Text(doc.At(owner, "uid"))})
	}
	return o, true
}

// named is whether an object has a type and a name that an install gives one of its own: what the
// service's package makes, what its server makes, and the Endpoints that Kubernetes makes under
// the Service's name. In the service's own vSphere Namespace, that pair is VKS Terminal's.
func named(o object) bool {
	return slices.Contains(installMakes, o.String()) || o.String() == "endpoints/"+serviceName
}

// toolbox is whether a pod is a user's toolbox, as the server makes and finds them: by its label,
// and the annotation that names its user.
func toolbox(o object) bool {
	return o.kind == "pods" && o.label(nameLabel) == toolboxName && doc.Text(o.annotations[userAnnotation]) != ""
}

// The kinds of object, as an owner reference gives them, whose children Kubernetes names by
// itself: the server's Deployment (its ReplicaSets) and its Service (its EndpointSlices).
var parents = []string{"Deployment", "Service"}

// like is whether an object has a label or a name like those of VKS Terminal for vCenter's. That
// alone does not show whose it is: anyone can give an object in the vSphere Namespace such a name.
func like(name string, labels map[string]any) bool {
	label := func(key string) string { return doc.Text(labels[key]) }
	return label(partOfLabel) == serviceName ||
		label(nameLabel) == serviceName || label(nameLabel) == toolboxName ||
		label("kubernetes.io/service-name") == serviceName ||
		name == serviceName || strings.HasPrefix(name, serviceName+"-") || strings.HasPrefix(name, serviceName+".")
}

// whose sorts the objects of a vSphere Namespace. An object is VKS Terminal for vCenter's, to
// delete, only if something shows that it is: a type and a name that an install makes; a toolbox
// pod's label and user; or an owner reference, which only what made an object gives it: to the
// server's Deployment or its Service by name (a ReplicaSet, an EndpointSlice), or by UID to an
// object that is VKS Terminal's (the server's pod, which is its ReplicaSet's). One that only has
// its label, or a name like its own, is unsure: shown apart, and never deleted here.
func whose(all []object) (ours, unsure []object, vcenter, theirs []string) {
	mine := make([]bool, len(all))
	uids := map[string]bool{}
	claim := func(i int) {
		mine[i] = true
		if all[i].uid != "" {
			uids[all[i].uid] = true
		}
	}
	for i, o := range all {
		if !vcenters(o.kind, o.name) && (named(o) || toolbox(o)) {
			claim(i)
		}
	}
	child := func(o object) bool {
		for _, owner := range o.owners {
			if (owner.uid != "" && uids[owner.uid]) || (owner.name == serviceName && slices.Contains(parents, owner.kind)) {
				return true
			}
		}
		return false
	}
	// A pod is its ReplicaSet's, which is the Deployment's: until a pass finds no more.
	for more := true; more; {
		more = false
		for i, o := range all {
			if !mine[i] && !vcenters(o.kind, o.name) && child(o) {
				claim(i)
				more = true
			}
		}
	}
	for i, o := range all {
		switch {
		case vcenters(o.kind, o.name):
			vcenter = append(vcenter, o.String())
		case mine[i]:
			ours = append(ours, o)
		case like(o.name, o.labels):
			unsure = append(unsure, o)
		default:
			theirs = append(theirs, o.String())
		}
	}
	byName := func(a, b object) int { return strings.Compare(a.String(), b.String()) }
	slices.SortFunc(ours, byName)
	slices.SortFunc(unsure, byName)
	slices.Sort(vcenter)
	slices.Sort(theirs)
	return ours, unsure, vcenter, theirs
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

// inventory is what a sweep found in the service's vSphere Namespace. Each list is in order, so
// that two sweeps of the same things read the same.
type inventory struct {
	ours      []object          // shown to be VKS Terminal for vCenter's: what --remove deletes
	unsure    []object          // its label, or a name like its own, and nothing that shows whose: never deleted here
	vcenters  []string          // what vCenter made for the service, and deletes itself
	theirs    []string          // anything else: the Supervisor's own, or someone else's
	unchecked []unchecked       // what could not be listed
	types     map[string]string // the API path of each type, for objectPath
}

// has is whether TYPE/NAME is among VKS Terminal for vCenter's.
func (found *inventory) has(name string) bool {
	return slices.ContainsFunc(found.ours, func(o object) bool { return o.String() == name })
}

// names is objects, each as TYPE/NAME.
func names(objects []object) []string {
	list := make([]string, len(objects))
	for i, o := range objects {
		list[i] = o.String()
	}
	return list
}

// notAList is why a type is not checked when the Supervisor's answer about it is not a list of
// objects with names: such an answer says nothing about what is there.
const notAList = "the Supervisor's answer is not a list of objects"

// sweep is every object in ns, of every type the Supervisor's Kubernetes API can list there, but
// events (a record of what happened, which expires on its own). It fails, with why, if the API
// does not say which types it has. An answer that is not the list that was asked for is not an
// empty one: the type is then among those that could not be checked.
func (in *installer) sweep(ctx context.Context, ns string) (*inventory, error) {
	found := &inventory{types: map[string]string{}}
	groups, ok := in.kube.Get(ctx, "/apis")
	if !ok || len(groups.Body) == 0 {
		return nil, fmt.Errorf("the Supervisor's API groups: %s", groups.Why())
	}
	versions := []string{"v1"}
	list, _ := doc.Parse(groups.Body)
	listed, isList := doc.At(list, "groups").([]any)
	if !isList {
		return nil, errors.New("the Supervisor's API groups: its answer is not a list of groups")
	}
	for _, group := range listed {
		if gv := doc.Text(doc.At(group, "preferredVersion", "groupVersion")); gv != "" {
			versions = append(versions, gv)
		}
	}
	var all []object
	for _, gv := range versions {
		base, group, suffix := "/api/v1", "", ""
		if gv != "v1" {
			group, _, _ = strings.Cut(gv, "/")
			base, suffix = "/apis/"+gv, "."+group
		}
		resources := in.kube.Call(ctx, http.MethodGet, base)
		list, _ := doc.Parse(resources.Body)
		kinds, isList := doc.At(list, "resources").([]any)
		switch {
		case resources.OK() && isList:
		case gv == "v1" && resources.OK():
			return nil, errors.New("the Supervisor's core API: its answer is not a list of types")
		case gv == "v1":
			return nil, fmt.Errorf("the Supervisor's core API: %s", resources.Why())
		case resources.OK():
			found.unchecked = append(found.unchecked, unchecked{group, true, "the Supervisor's answer is not a list of types"})
			continue
		default:
			found.unchecked = append(found.unchecked, unchecked{group, true, resources.Why()})
			continue
		}
		for _, resource := range kinds {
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
				of, whole := objectsOf(kind, objects.Body)
				if !whole {
					found.unchecked = append(found.unchecked, unchecked{kind, false, notAList})
					continue
				}
				all = append(all, of...)
			case objects.Code == http.StatusNotFound: // the namespace is gone, or the type with it
			default:
				found.unchecked = append(found.unchecked, unchecked{kind, false, objects.Why()})
			}
		}
	}
	found.ours, found.unsure, found.vcenters, found.theirs = whose(all)
	slices.SortFunc(found.unchecked, func(a, b unchecked) int { return strings.Compare(a.kind, b.kind) })
	return found, nil
}

// objectsOf is the objects in the Supervisor's answer to a list of that type. whole is false if
// the answer is not a list, or holds something without a name: it then says nothing about what is
// there, and is not taken for a list of nothing.
func objectsOf(kind string, body []byte) (objects []object, whole bool) {
	list, _ := doc.Parse(body)
	answer, isObject := list.(map[string]any)
	if !isObject {
		return nil, false
	}
	var items []any
	switch listed := answer["items"].(type) {
	case []any:
		items = listed
	case nil:
		// A list of nothing may leave its items out, if it says that it is a list.
		if !strings.HasSuffix(doc.Text(answer["kind"]), "List") {
			return nil, false
		}
	default:
		return nil, false
	}
	for _, item := range items {
		o, ok := objectOf(kind, item)
		if !ok {
			return nil, false
		}
		objects = append(objects, o)
	}
	return objects, true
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
	showUnsure(to, ns, found)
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

// showUnsure says which objects in ns have VKS Terminal's label, or a name like its own, and
// nothing that shows whose they are.
func showUnsure(to report, ns string, found *inventory) {
	if len(found.unsure) == 0 {
		return
	}
	to.Note("Not shown to be %s's, so not counted, and left by --remove (its label, or a name like its own, and nothing else that says so; "+
		"if one is yours to delete, delete it by hand):", product)
	for _, object := range found.unsure {
		to.Note("  %s", object)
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
	// Each wait is limited by its tries, and by the time they add up to: a Supervisor that is slow
	// to answer does not stretch it.
	start, end := &retries{tries: namespaceStartTries, pause: 5 * time.Second}, &retries{tries: namespaceEndTries, pause: 5 * time.Second}
	for {
		state, why = in.namespaceNow(ctx, ns)
		switch {
		case ctx.Err() != nil:
			return state, why
		case state == namespaceThere && uninstalled && start.again():
		case state == namespaceGoing && end.again():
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

// toolboxes is the users' toolbox pods in ns. ok is false if the Supervisor did not say; why then
// says why, and unsure whether another try could get another answer. A vSphere Namespace that is
// gone has none.
func (in *installer) toolboxes(ctx context.Context, ns string) (pods []object, why string, unsure, ok bool) {
	answer, ok := in.kube.Get(ctx, "/api/v1/namespaces/"+ns+"/pods"+toolboxQuery)
	if !ok {
		return nil, answer.Why(), answer.Unsure(), false
	}
	if answer.Code == http.StatusNotFound {
		return nil, "", false, true
	}
	listed, whole := objectsOf("pods", answer.Body)
	if !whole {
		return nil, notAList, false, false
	}
	for _, pod := range listed {
		if toolbox(pod) {
			pods = append(pods, pod)
		}
	}
	return pods, "", false, true
}

// another is why an object of a name is there after the one this run read is gone.
const another = "another object has this name now, made after this run read what to delete, so it is not deleted"

// deleteObjects deletes the objects given and every user's toolbox pod in ns, and waits until they
// are gone: five minutes at most, and not at all for what the Supervisor refuses. Each is asked for
// once, by its UID, so that the object deleted is the one that was read; from then on it is only
// read, until a 404 says that it is gone, or its name is another object's. It gives what is left, a
// line for each with the reason; nothing once everything is gone.
func (in *installer) deleteObjects(ctx context.Context, ns string, types map[string]string, objects ...object) (left []string) {
	type state struct {
		object
		asked bool   // the Supervisor took the delete
		done  bool   // gone, refused, or its name is another object's now
		why   string // why it is left; empty once it is gone
	}
	var all []*state
	add := func(o object) {
		if !slices.ContainsFunc(all, func(known *state) bool { return known.String() == o.String() && known.uid == o.uid }) {
			all = append(all, &state{object: o})
		}
	}
	for _, o := range objects {
		add(o)
	}
	end := time.Now().Add(5 * time.Minute)
	for try := 1; ; try++ {
		left = nil
		waiting := false
		// The toolbox pods there now: one made since the last look goes too.
		pods, why, unsure, ok := in.toolboxes(ctx, ns)
		if !ok {
			left = append(left, "the toolbox pods, which could not be listed: "+why)
			waiting = unsure
		}
		for _, pod := range pods {
			add(pod)
		}
		for _, o := range all {
			path := objectPath(types, ns, o.String())
			switch {
			case o.done:
			case o.uid == "":
				o.done, o.why = true, "the Supervisor gave no UID for it, so it cannot be told from another of its name: not deleted"
			case !o.asked:
				switch answer := in.kube.Delete(ctx, path, o.uid); {
				case answer.Code == http.StatusNotFound:
					o.done, o.why = true, ""
				case answer.Code == http.StatusConflict:
					o.done, o.why = true, another
				case answer.OK():
					o.asked, o.why = true, "still being deleted"
				case answer.Unsure():
					o.why = answer.Why()
				default:
					o.done, o.why = true, answer.Why()
				}
			default:
				answer, said := in.kube.Get(ctx, path)
				value, _ := doc.Parse(answer.Body)
				switch {
				case said && answer.Code == http.StatusNotFound:
					o.done, o.why = true, ""
				case !said && answer.Unsure():
					o.why = answer.Why()
				case !said:
					o.done, o.why = true, answer.Why()
				case doc.Text(doc.At(value, "metadata", "uid")) != o.uid:
					o.done, o.why = true, another
				default:
					o.why = "still being deleted"
				}
			}
			if o.why != "" {
				left = append(left, o.String()+": "+o.why)
			}
			waiting = waiting || !o.done
		}
		if !waiting || try == 60 || ctx.Err() != nil || !time.Now().Before(end) {
			return left
		}
		in.wait(5 * time.Second)
	}
}

// The vSphere Namespaces that the Supervisor labels as the service's, with the first part of its ID.
const labelledNamespaces = "/api/v1/namespaces?labelSelector=appplatform.vmware.com%2FserviceId%3D" + serviceName

var namespaceLine = regexp.MustCompile(`^namespace: *"?([a-z0-9-]*)"? *$`)

// serviceNamespace is the service's vSphere Namespace, as vCenter and the Supervisor have it now:
// see namespaceOf. A vCenter that is busy is asked again, for two minutes.
func (in *installer) serviceNamespace(ctx context.Context) (string, error) {
	installed, record, err := in.vc.Exists(ctx, in.servicePath())
	if err != nil {
		return "", err
	}
	return in.namespaceOf(ctx, installed, record)
}

// namespaceOf is the service's vSphere Namespace. vCenter's record of the installed service names
// it, and the Supervisor labels it with the service's ID; with the service no longer installed,
// the one labelled namespace. installed is whether vCenter has the service on the Supervisor, and
// record its answer about it then. The namespace is empty if there is none; it fails if the two
// disagree, or several are labelled, rather than guess at a namespace that someone else could have
// named. It fails too if vCenter or the Supervisor does not say: an answer that is not the record,
// or not the list, is not one that says there is none.
func (in *installer) namespaceOf(ctx context.Context, installed bool, record vsphere.Answer) (string, error) {
	var named []string
	if installed {
		value, _ := doc.Parse(record.Body)
		if _, isObject := value.(map[string]any); !isObject {
			return "", fmt.Errorf("vCenter's answer about the service is not one this installer knows: %s", record.Head(300))
		}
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
	listed, whole := objectsOf("namespaces", answer.Body)
	if !whole {
		return "", errors.New("could not list the service's vSphere Namespaces on the Supervisor: " + notAList)
	}
	var labelled []string
	for _, namespace := range listed {
		if strings.HasPrefix(namespace.name, namespacePrefix) {
			labelled = append(labelled, namespace.name)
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
