// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import "testing"

// Whose an object in the service's vSphere Namespace is: VKS Terminal's (to delete), vCenter's own
// for the service (only vCenter deletes those), or neither.
func TestWhose(t *testing.T) {
	part := map[string]any{"app.kubernetes.io/part-of": "vks-terminal-vcenter"}
	for _, c := range []struct {
		kind, name string
		labels     map[string]any
		whose      string
	}{
		{"deployments.apps", "vks-terminal-vcenter", nil, "ours"},
		{"secrets", "vks-terminal-vcenter-tls", nil, "ours"},
		{"pods", "toolbox-1a2b", map[string]any{"app.kubernetes.io/name": "vks-terminal-vcenter-toolbox"}, "ours"},
		{"widgets.example.com", "anything", part, "ours"},
		{"endpointslices.discovery.k8s.io", "x-abc12", map[string]any{"kubernetes.io/service-name": "vks-terminal-vcenter"}, "ours"},
		// What vCenter makes for each version it has, however it names the version.
		{"packages.data.packaging.carvel.dev", "vks-terminal-vcenter.b-team-hq.github.io.0.5.0", nil, "vcenter's"},
		{"packages.data.packaging.carvel.dev", "vks-terminal-vcenter.b-team-hq.github.io.v1.2.3", nil, "vcenter's"},
		{"packagemetadatas.data.packaging.carvel.dev", "vks-terminal-vcenter.b-team-hq.github.io", nil, "vcenter's"},
		// A package of that name is vCenter's whatever its labels; another type of that name is not.
		{"packages.data.packaging.carvel.dev", "vks-terminal-vcenter.b-team-hq.github.io.0.5.0", part, "vcenter's"},
		{"configmaps", "vks-terminal-vcenter.b-team-hq.github.io.0.5.0", nil, "ours"},
		// The Supervisor's own, and other services' packages, which every vSphere Namespace shows.
		{"packages.data.packaging.carvel.dev", "antrea.tanzu.vmware.com.1.11.1", nil, "theirs"},
		{"packages.data.packaging.carvel.dev", "vks-terminal.b-team-hq.github.io.0.12.0", nil, "theirs"},
		{"images.imagecontroller.vmware.com", "vks-terminal-vcente-6cab7621-v42702", nil, "theirs"},
		{"configmaps", "kube-root-ca.crt", nil, "theirs"},
		{"serviceaccounts", "default", nil, "theirs"},
	} {
		whose := "theirs"
		switch {
		case vcenters(c.kind, c.name):
			whose = "vcenter's"
		case ours(c.name, c.labels):
			whose = "ours"
		}
		if whose != c.whose {
			t.Errorf("%s/%s with labels %v is %s, not %s", c.kind, c.name, c.labels, whose, c.whose)
		}
	}
}
