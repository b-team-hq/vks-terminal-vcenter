// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/doc"
)

// --- The check an install ends with: what is there, against what an install makes ------------------

// What an install makes in the service's vSphere Namespace under a name of its own: the package's
// objects, and the server's. An install that leaves one of them out is not whole.
var installMakes = []string{
	"deployments.apps/" + serviceName, "services/" + serviceName, "serviceaccounts/" + serviceName,
	"roles.rbac.authorization.k8s.io/" + serviceName, "rolebindings.rbac.authorization.k8s.io/" + serviceName,
	"configmaps/" + serviceName + "-settings", "secrets/" + serviceName + "-tls", "configmaps/" + serviceName + "-certificate",
}

// What Kubernetes makes for those, under their name, or under names of its own that start with it
// (those end in -).
var kubernetesMakes = []string{
	"replicasets.apps/" + serviceName + "-", "pods/" + serviceName + "-",
	"endpoints/" + serviceName, "endpointslices.discovery.k8s.io/" + serviceName + "-",
}

// serverPods is what the names of the server's pods start with, as TYPE/NAME.
const serverPods = "pods/" + serviceName + "-"

// installed is whether object, TYPE/NAME, is something an install makes.
func installed(object string) bool {
	return slices.Contains(installMakes, object) || slices.ContainsFunc(kubernetesMakes, func(made string) bool {
		return object == made || strings.HasSuffix(made, "-") && strings.HasPrefix(object, made)
	})
}

// before signs in to the Supervisor, and gives what is in the service's vSphere Namespace before an
// install changes anything: nil if the service has none.
func (in *installer) before(ctx context.Context) (*inventory, error) {
	if err := in.supervisorLogin(ctx); err != nil {
		return nil, err
	}
	ns, err := in.serviceNamespace(ctx)
	if err != nil || ns == "" {
		return nil, err
	}
	// A vSphere Namespace that the Supervisor is deleting is the one a service removed a moment ago
	// had: the install makes another, and what is in the old one says nothing about what it makes.
	if state, _ := in.namespaceNow(ctx, ns); state == namespaceGoing {
		in.con.Note("The Supervisor is still deleting %s, the vSphere Namespace the service had before: what is in it is not held against this install", ns)
		return nil, nil
	}
	found, err := in.sweep(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("could not list what is in %s: %v. Nothing changed.", ns, err)
	}
	return found, nil
}

// checkInstall is the inventory an install ends with: everything --status shows, read again, and
// held against what an install makes. What --remove removes is what this finds, so an install that
// leaves something this cannot find, or cannot check, fails here rather than at a remove that
// reports everything gone. before is what was there before the install.
//
// It fails, with the service installed, if vCenter does not have the service, this version and the
// plugin as the install left them; if an object an install makes is not there; or if a type that
// VKS Terminal makes cannot be listed.
func (in *installer) checkInstall(ctx context.Context, before *inventory) error {
	unfinished := func(err error) error {
		return fmt.Errorf("installed, but the check of what is there did not finish: %v. --status runs it again.", err)
	}
	in.con.Info("Checking what is there against what an install makes")
	// vCenter can configure a service once more, for a few seconds, after it has reported it
	// configured: a lab's did. That is the install still ending and not a difference, so the check
	// waits for it. What it ends in is read below, and held against what an install makes.
	if status, _, _, err := in.serviceState(ctx); err == nil && status == "CONFIGURING" {
		in.con.Note("vCenter is configuring the service again: waiting for that to end")
		_ = in.untilConfigured(ctx)
	}
	var differs []string
	differ := func(format string, args ...any) { differs = append(differs, fmt.Sprintf(format, args...)) }

	has, err := in.showVCenter(ctx, in.con)
	if err != nil {
		return unfinished(err)
	}
	if has.state != "CONFIGURED" || has.current != in.serviceVersion {
		differ("the service on Supervisor %s: %s, not CONFIGURED at version %s", in.sup.Name,
			strings.TrimSpace(has.state+" "+has.current), in.serviceVersion)
	}
	if !slices.Contains(has.versions, in.serviceVersion) {
		differ("the service in vCenter: no version %s", in.serviceVersion)
	}
	version, _ := pluginVersion(in.serviceVersion)
	switch registered, address := doc.Text(doc.At(has.plugin, "version")), doc.Text(doc.At(has.plugin, "client", 0, "url")); {
	case has.plugin == nil:
		differ("the plugin: not registered")
	case registered != version || address != in.manifestAddress():
		differ("the plugin: registered at version %s, %s, not at version %s, %s", registered, address, version, in.manifestAddress())
	}

	found, err := in.sweep(ctx, in.ns)
	if err != nil {
		return unfinished(fmt.Errorf("could not list what is in %s: %v", in.ns, err))
	}
	toolboxes, why, _, listed := in.toolboxes(ctx, in.ns)
	if !listed {
		differ("the toolbox pods, which could not be listed: %s", why)
	}
	in.con.Info("vSphere Namespace %s, address %s", in.ns, in.address)
	if len(found.ours) > 0 {
		in.con.Note("%s's objects in %s:", product, in.ns)
		for _, object := range found.ours {
			in.con.Note("  %s", object)
		}
	}
	// What is VKS Terminal's by its name or label, and is not what an install makes: something an
	// older version left, which --remove deletes too.
	var others []string
	for _, object := range found.ours {
		if !installed(object) && !slices.Contains(toolboxes, object) {
			others = append(others, object)
		}
	}
	if len(others) > 0 {
		in.con.Note("Of those, not what this version's install makes (an older version's, perhaps; --remove deletes them too):")
		for _, object := range others {
			in.con.Note("  %s", object)
		}
	}
	if len(found.vcenters) > 0 {
		in.con.Note("%s", vcentersHeading(in.ns))
		for _, object := range found.vcenters {
			in.con.Note("  %s", object)
		}
	}
	// The rest is not VKS Terminal's, and long: counted here, and listed by --status.
	var unlisted []string // the types VKS Terminal makes that could not be listed
	var rest []string
	if len(found.theirs) > 0 {
		rest = append(rest, fmt.Sprintf("%d other objects in %s", len(found.theirs), in.ns))
	}
	n := 0
	for _, u := range found.unchecked {
		if u.product() {
			differ("%s (could not be listed, so it could not be checked)", u)
			unlisted = append(unlisted, u.kind)
		} else {
			n++
		}
	}
	if n > 0 {
		rest = append(rest, fmt.Sprintf("%d types that could not be listed, none of them one that %s makes", n, product))
	}
	if len(rest) > 0 {
		in.con.Note("Left out here, as not %s's (--status lists them): %s", product, strings.Join(rest, ", and "))
	}

	// What an install makes, and is not there: but for what could not be listed, which is said.
	checked := func(object string) bool {
		kind, _, _ := strings.Cut(object, "/")
		_, group, _ := strings.Cut(kind, ".")
		return !slices.Contains(unlisted, kind) && (group == "" || !slices.Contains(unlisted, group))
	}
	for _, object := range installMakes {
		if checked(object) && !slices.Contains(found.ours, object) {
			differ("%s: not there", object)
		}
	}
	if checked(serverPods) && !slices.ContainsFunc(found.ours, func(object string) bool { return strings.HasPrefix(object, serverPods) }) {
		differ("%s…, the server's pod: not there", serverPods)
	}
	if before != nil {
		was := func(object string) bool { return slices.Contains(before.ours, object) }
		is := func(object string) bool { return slices.Contains(found.ours, object) }
		if made := slices.DeleteFunc(slices.Clone(found.ours), was); len(made) > 0 {
			in.con.Note("New since before this run: %s", strings.Join(made, ", "))
		}
		if gone := slices.DeleteFunc(slices.Clone(before.ours), is); len(gone) > 0 {
			in.con.Note("Gone since before this run: %s", strings.Join(gone, ", "))
		}
	}

	if len(differs) > 0 {
		in.con.Info("Installed, but not everything is as an install leaves it:")
		for _, line := range differs {
			in.con.Note("%s", line)
		}
		return errors.New("installed, but what is there differs from what an install makes, or could not be checked (above): " +
			"--status shows it all again")
	}
	in.con.Note("Everything an install makes is there, each found the way --remove finds it")
	return nil
}
