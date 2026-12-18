// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package signpost keeps a link to the terminal in every vSphere Namespace, where its users find
// it in the Local Consumption Interface (LCI): a Deployment named open-vks-terminal, with no
// replicas, whose annotation holds the terminal's address. LCI lists the Deployment for every user
// of the vSphere Namespace, and its YAML view shows the address as a link. Nothing runs: the
// Deployment is only something LCI shows.
//
// The package installs an admission policy that lets only this server create or change a
// Deployment of that name, so that no one else can put another address there. Each link is owned
// by that policy (an owner reference): when the policy goes, because the service is uninstalled or
// the setting is turned off, Kubernetes deletes the links, and no link outlasts its protection.
package signpost

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
)

const (
	// Name is the link's Deployment, in each vSphere Namespace. The admission policy reserves it.
	Name = "open-vks-terminal"
	// Policy is the ValidatingAdmissionPolicy that reserves Name, and the links' owner.
	Policy = "vks-terminal-vcenter-signpost"
	// OpenAnnotation holds the terminal's address, and AboutAnnotation says what it is for. LCI's
	// YAML view shows them in this order.
	OpenAnnotation  = "vks-terminal-vcenter.b-team-hq.github.io/open"
	AboutAnnotation = "vks-terminal-vcenter.b-team-hq.github.io/about"
	// About is AboutAnnotation's text.
	About = "A link, not a workload. For a terminal with kubectl, signed in as you, for this vSphere Namespace and its VKS " +
		"clusters: open the address in the annotation below in a new browser tab (Ctrl+click it in this view)."
	// Every is how often Run looks for vSphere Namespaces without the link.
	Every = 5 * time.Minute
)

// Publisher keeps the links, with the server's service account.
type Publisher struct {
	Kube *kube.Client
	// Address is where users open the terminal: a host name or an address, with a port or without.
	Address string
	// Image is the image the Deployment's template names: the toolbox image. With no replicas it
	// is never pulled.
	Image string

	last string // the last pass's summary, logged when it changes
}

// URL is the address the links hold.
func (p *Publisher) URL() string { return "https://" + p.Address + "/" }

// Run keeps the links until ctx ends: at once, then every Every.
func (p *Publisher) Run(ctx context.Context) {
	tick := time.NewTicker(Every)
	defer tick.Stop()
	for {
		pass, cancel := context.WithTimeout(ctx, 2*time.Minute)
		summary := p.Sync(pass)
		cancel()
		if summary != p.last {
			log.Printf("links for LCI (%s): %s", p.URL(), summary)
			p.last = summary
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Sync makes sure every vSphere Namespace has the link, and returns what it found and did, for the
// log. It places none unless the admission policy that protects them is there.
func (p *Publisher) Sync(ctx context.Context) string {
	var policy struct {
		Metadata struct {
			UID string `json:"uid"`
		} `json:"metadata"`
	}
	err := p.Kube.Do(ctx, "GET", "/apis/admissionregistration.k8s.io/v1/validatingadmissionpolicies/"+Policy, nil, &policy)
	if err != nil || policy.Metadata.UID == "" {
		return fmt.Sprintf("none placed: the admission policy %s, which protects them, could not be read (%v)", Policy, err)
	}
	var list struct {
		Items []namespace `json:"items"`
	}
	if err := p.Kube.Do(ctx, "GET", "/api/v1/namespaces", nil, &list); err != nil {
		return fmt.Sprintf("the vSphere Namespaces could not be listed: %v", err)
	}
	counts := map[string]int{}
	var problems []string
	for _, ns := range list.Items {
		if !ns.tenant() {
			continue
		}
		did, err := p.ensure(ctx, ns.Metadata.Name, policy.Metadata.UID)
		if err != nil {
			problems = append(problems, ns.Metadata.Name+": "+err.Error())
			continue
		}
		counts[did]++
	}
	sort.Strings(problems)
	summary := fmt.Sprintf("%d in place, %d placed, %d put right, %d taken over",
		counts[inPlace], counts[placed], counts[putRight], counts[takenOver])
	if len(problems) > 0 {
		summary += "; " + strings.Join(problems, "; ")
	}
	return summary
}

type namespace struct {
	Metadata struct {
		Name              string            `json:"name"`
		Labels            map[string]string `json:"labels"`
		DeletionTimestamp string            `json:"deletionTimestamp"`
	} `json:"metadata"`
}

// tenant reports whether a Kubernetes namespace of the Supervisor is a vSphere Namespace for
// users' workloads: the Supervisor labels every vSphere Namespace with its cluster's ID, and a
// Supervisor Service's with the service's ID as well.
func (n namespace) tenant() bool {
	name, labels := n.Metadata.Name, n.Metadata.Labels
	if labels["vSphereClusterID"] == "" || labels["appplatform.vmware.com/serviceId"] != "" || n.Metadata.DeletionTimestamp != "" {
		return false
	}
	for _, p := range []string{"svc-", "vmware-system-", "kube-"} {
		if strings.HasPrefix(name, p) {
			return false
		}
	}
	return true
}

// What ensure did.
const (
	inPlace   = "in place"
	placed    = "placed"
	putRight  = "put right"
	takenOver = "taken over"
)

type deployment struct {
	Metadata struct {
		UID             string            `json:"uid"`
		ResourceVersion string            `json:"resourceVersion"`
		Annotations     map[string]string `json:"annotations"`
		OwnerReferences []struct {
			UID string `json:"uid"`
		} `json:"ownerReferences"`
	} `json:"metadata"`
	Spec struct {
		Replicas *int `json:"replicas"`
		Template struct {
			Spec struct {
				Containers []struct {
					Image string `json:"image"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

// ensure makes the vSphere Namespace's link what it should be.
//
// A Deployment of the link's name that this server did not make (it is not owned by the policy)
// was made before the policy reserved the name. With no replicas it is replaced: it runs nothing,
// and it may hold another address under the name users are told to trust. With replicas it is
// someone's workload, and is left alone and reported.
func (p *Publisher) ensure(ctx context.Context, ns, owner string) (string, error) {
	base := "/apis/apps/v1/namespaces/" + url.PathEscape(ns) + "/deployments"
	var have deployment
	err := p.Kube.Do(ctx, "GET", base+"/"+Name, nil, &have)
	if kube.IsNotFound(err) {
		if err := p.Kube.Do(ctx, "POST", base, p.Deployment(ns, owner, ""), nil); err != nil {
			return "", fmt.Errorf("placing the link: %w", err)
		}
		return placed, nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the link: %w", err)
	}
	ours := false
	for _, o := range have.Metadata.OwnerReferences {
		ours = ours || o.UID == owner
	}
	replicas := 1
	if have.Spec.Replicas != nil {
		replicas = *have.Spec.Replicas
	}
	switch {
	case ours && replicas == 0 && have.Metadata.Annotations[OpenAnnotation] == p.URL() &&
		have.Metadata.Annotations[AboutAnnotation] == About && p.runs(have):
		return inPlace, nil
	case ours:
		if err := p.Kube.Do(ctx, "PUT", base+"/"+Name, p.Deployment(ns, owner, have.Metadata.ResourceVersion), nil); err != nil {
			return "", fmt.Errorf("putting the link right: %w", err)
		}
		return putRight, nil
	case replicas != 0:
		return "", errors.New("a Deployment named " + Name + " that is not VKS Terminal's runs there: left alone, and no link placed")
	}
	// The one that was read, and no other: a delete that names the UID.
	gone := map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": map[string]string{"uid": have.Metadata.UID}}
	if err := p.Kube.Do(ctx, "DELETE", base+"/"+Name, gone, nil); err != nil && !kube.IsNotFound(err) {
		return "", fmt.Errorf("removing a Deployment named %s that is not VKS Terminal's: %w", Name, err)
	}
	if err := p.Kube.Do(ctx, "POST", base, p.Deployment(ns, owner, ""), nil); err != nil {
		return "", fmt.Errorf("placing the link: %w", err)
	}
	return takenOver, nil
}

func (p *Publisher) runs(d deployment) bool {
	c := d.Spec.Template.Spec.Containers
	return len(c) == 1 && c[0].Image == p.Image
}

// Deployment is the link for vSphere Namespace ns, owned by the admission policy with UID owner.
// resourceVersion is the one to replace, or empty to create.
func (p *Publisher) Deployment(ns, owner, resourceVersion string) map[string]any {
	labels := map[string]string{"app.kubernetes.io/name": Name, "app.kubernetes.io/part-of": "vks-terminal-vcenter"}
	meta := map[string]any{
		"name": Name, "namespace": ns, "labels": labels,
		"annotations": map[string]string{AboutAnnotation: About, OpenAnnotation: p.URL()},
		"ownerReferences": []map[string]any{{
			"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingAdmissionPolicy", "name": Policy, "uid": owner,
		}},
	}
	if resourceVersion != "" {
		meta["resourceVersion"] = resourceVersion
	}
	return map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment", "metadata": meta,
		"spec": map[string]any{
			"replicas": 0,
			"selector": map[string]any{"matchLabels": map[string]string{"app.kubernetes.io/name": Name}},
			"template": map[string]any{
				"metadata": map[string]any{"labels": labels},
				"spec": map[string]any{
					"automountServiceAccountToken": false,
					"containers":                   []map[string]any{{"name": "link", "image": p.Image, "command": []string{"sleep", "infinity"}}},
				},
			},
		},
	}
}
