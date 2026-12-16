// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"slices"
	"strings"
	"testing"
)

// Whose an object in the service's vSphere Namespace is: VKS Terminal's (to delete), only if
// something shows that it is; vCenter's own for the service (only vCenter deletes those); not
// shown to be anyone's, though it has a label or a name like VKS Terminal's; or neither.
func TestWhose(t *testing.T) {
	const part, name, user = "app.kubernetes.io/part-of", "app.kubernetes.io/name", "vks-terminal-vcenter.b-team-hq.github.io/user"
	labels := func(pairs ...string) map[string]any {
		m := map[string]any{}
		for i := 0; i < len(pairs); i += 2 {
			m[pairs[i]] = pairs[i+1]
		}
		return m
	}
	server := labels(name, "vks-terminal-vcenter", part, "vks-terminal-vcenter")
	all := []struct {
		object
		whose string
	}{
		// What an install makes under a name of its own, with or without its labels.
		{object{kind: "deployments.apps", name: "vks-terminal-vcenter", uid: "d-1", labels: server}, "ours"},
		{object{kind: "services", name: "vks-terminal-vcenter", uid: "s-1"}, "ours"},
		{object{kind: "secrets", name: "vks-terminal-vcenter-tls"}, "ours"},
		{object{kind: "configmaps", name: "vks-terminal-vcenter-settings"}, "ours"},
		{object{kind: "configmaps", name: "vks-terminal-vcenter-certificate"}, "ours"},
		{object{kind: "endpoints", name: "vks-terminal-vcenter"}, "ours"},
		// What Kubernetes makes for those says so itself: by the owner's name, or its UID.
		{object{kind: "replicasets.apps", name: "vks-terminal-vcenter-7988666c9b", uid: "r-1", labels: server,
			owners: []reference{{"Deployment", "vks-terminal-vcenter", "d-1"}}}, "ours"},
		{object{kind: "replicasets.apps", name: "vks-terminal-vcenter-5d8f7", uid: "r-0", owners: []reference{{"Deployment", "vks-terminal-vcenter", "d-0"}}}, "ours"},
		{object{kind: "pods", name: "vks-terminal-vcenter-7988666c9b-bvhp9", uid: "p-1", labels: server,
			owners: []reference{{"ReplicaSet", "vks-terminal-vcenter-7988666c9b", "r-1"}}}, "ours"},
		{object{kind: "endpointslices.discovery.k8s.io", name: "vks-terminal-vcenter-mvkw5",
			owners: []reference{{"Service", "vks-terminal-vcenter", "s-1"}}}, "ours"},
		{object{kind: "endpointslices.discovery.k8s.io", name: "another-name", owners: []reference{{"Service", "vks-terminal-vcenter", "s-1"}}}, "ours"},
		// A user's toolbox, as the server makes and finds it: its label, and the user it is for.
		{object{kind: "pods", name: "toolbox-someone-1a2b3c4d", labels: labels(name, "vks-terminal-vcenter-toolbox", part, "vks-terminal-vcenter"),
			annotations: labels(user, "someone@vsphere.local")}, "ours"},

		// Its label, or a name like its own, and nothing else: anyone can give an object those.
		{object{kind: "persistentvolumeclaims", name: "vks-terminal-vcenter-backup"}, "unsure"},
		{object{kind: "widgets.example.com", name: "anything", labels: labels(part, "vks-terminal-vcenter")}, "unsure"},
		{object{kind: "pods", name: "toolbox-nobody", labels: labels(name, "vks-terminal-vcenter-toolbox")}, "unsure"},
		{object{kind: "pods", name: "vks-terminal-vcenter-0000-zzzzz", labels: server, owners: []reference{{"ReplicaSet", "vks-terminal-vcenter-0000", "gone"}}}, "unsure"},
		{object{kind: "pods", name: "vks-terminal-vcenter-debug", labels: server}, "unsure"},
		{object{kind: "endpointslices.discovery.k8s.io", name: "x-abc12", labels: labels("kubernetes.io/service-name", "vks-terminal-vcenter")}, "unsure"},
		{object{kind: "secrets", name: "vks-terminal-vcenter"}, "unsure"},
		{object{kind: "deployments.apps", name: "vks-terminal-vcenter-2"}, "unsure"},
		{object{kind: "configmaps", name: "vks-terminal-vcenter-settings-old"}, "unsure"},
		{object{kind: "configmaps", name: "vks-terminal-vcenter.b-team-hq.github.io.0.5.0"}, "unsure"},
		{object{kind: "replicasets.apps", name: "vks-terminal-vcenter-other", owners: []reference{{"Deployment", "someone-elses", "x-1"}}}, "unsure"},

		// What vCenter makes for each version it has, however it names the version, whatever its labels.
		{object{kind: "packages.data.packaging.carvel.dev", name: "vks-terminal-vcenter.b-team-hq.github.io.0.5.0"}, "vcenter's"},
		{object{kind: "packages.data.packaging.carvel.dev", name: "vks-terminal-vcenter.b-team-hq.github.io.v1.2.3", labels: labels(part, "vks-terminal-vcenter")}, "vcenter's"},
		{object{kind: "packagemetadatas.data.packaging.carvel.dev", name: "vks-terminal-vcenter.b-team-hq.github.io"}, "vcenter's"},

		// The Supervisor's own, other services' packages, which every vSphere Namespace shows, and
		// someone else's: an owner of another name, or one that is not VKS Terminal's.
		{object{kind: "packages.data.packaging.carvel.dev", name: "antrea.tanzu.vmware.com.1.11.1"}, "theirs"},
		{object{kind: "packages.data.packaging.carvel.dev", name: "vks-terminal.b-team-hq.github.io.0.12.0"}, "theirs"},
		{object{kind: "images.imagecontroller.vmware.com", name: "vks-terminal-vcente-6cab7621-v42702"}, "theirs"},
		{object{kind: "configmaps", name: "kube-root-ca.crt"}, "theirs"},
		{object{kind: "serviceaccounts", name: "default"}, "theirs"},
		{object{kind: "replicasets.apps", name: "web-5d8f7", uid: "w-1", owners: []reference{{"Deployment", "web", "w-0"}}}, "theirs"},
		{object{kind: "pods", name: "web-5d8f7-abcde", owners: []reference{{"ReplicaSet", "web-5d8f7", "w-1"}}}, "theirs"},
		{object{kind: "pods", name: "toolbox-of-another-product", annotations: labels(user, "someone@vsphere.local")}, "theirs"},
	}
	var objects []object
	for _, c := range all {
		objects = append(objects, c.object)
	}
	// Whatever order the Supervisor lists them in: a pod can come before the ReplicaSet that made it.
	for range 2 {
		ours, unsure, vcenter, theirs := whose(objects)
		for _, c := range all {
			got := "nowhere"
			switch name := c.String(); {
			case slices.Contains(names(ours), name):
				got = "ours"
			case slices.Contains(names(unsure), name):
				got = "unsure"
			case slices.Contains(vcenter, name):
				got = "vcenter's"
			case slices.Contains(theirs, name):
				got = "theirs"
			}
			if got != c.whose {
				t.Errorf("%s with labels %v, annotations %v and owners %v is %s, not %s", c.object, c.labels, c.annotations, c.owners, got, c.whose)
			}
		}
		if len(ours)+len(unsure)+len(vcenter)+len(theirs) != len(objects) {
			t.Errorf("%d objects became %d", len(objects), len(ours)+len(unsure)+len(vcenter)+len(theirs))
		}
		if list := names(ours); !slices.IsSorted(list) || !slices.IsSorted(names(unsure)) || !slices.IsSorted(vcenter) || !slices.IsSorted(theirs) {
			t.Errorf("the lists are not in order, so two looks at the same things would not read the same: %v", list)
		}
		slices.Reverse(objects)
	}
}

// What an install makes: every type of it is one that a sweep must be able to list, and each is
// one that --remove takes for VKS Terminal's by its type and name alone.
func TestInstallMakes(t *testing.T) {
	for _, made := range append(slices.Clone(installMakes), "endpoints/vks-terminal-vcenter", "replicasets.apps/x", "endpointslices.discovery.k8s.io/x", "pods/x") {
		kind, name, _ := strings.Cut(made, "/")
		if !slices.Contains(productTypes, kind) {
			t.Errorf("%s: its type is not among the types VKS Terminal makes, so a sweep that cannot list it would not say", made)
		}
		if name != "x" && !named(object{kind: kind, name: name}) {
			t.Errorf("%s: --remove would not take it for VKS Terminal's", made)
		}
	}
	for _, other := range []string{"endpoints/vks-terminal-vcenter-other", "secrets/vks-terminal-vcenter", "pods/vks-terminal-vcenter",
		"persistentvolumeclaims/vks-terminal-vcenter-tls", "packages.data.packaging.carvel.dev/vks-terminal-vcenter.b-team-hq.github.io.0.5.0"} {
		kind, name, _ := strings.Cut(other, "/")
		if named(object{kind: kind, name: name}) {
			t.Errorf("%s: a type and a name that no install makes is taken for VKS Terminal's", other)
		}
	}
}
