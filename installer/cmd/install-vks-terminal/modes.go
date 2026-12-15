// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/doc"
)

// --- What was asked -------------------------------------------------------------------------------

// install adds the service to vCenter, installs or upgrades it on the Supervisor, and registers
// the plugin.
func (in *installer) install(ctx context.Context) error {
	in.con.Note("%s is not signed by Broadcom: vCenter installs it as an unverified Supervisor Service.", product)
	if err := in.oneSupervisor(ctx); err != nil {
		return err
	}
	if err := in.keepSettings(ctx); err != nil {
		return err
	}
	if yes, err := in.con.Ask(fmt.Sprintf("Install %s %s on Supervisor %s, and register its plugin in vCenter %s?",
		product, in.serviceVersion, in.sup.Name, in.o.vcenter)); err != nil {
		return err
	} else if !yes {
		return errNothingChanged
	}
	// What is there before anything changes, so that the check at the end can say what this run
	// made: asked of the Supervisor first, which an install that cannot reach it would otherwise
	// find out with the service installed and the plugin not registered.
	before, err := in.before(ctx)
	if err != nil {
		return err
	}
	for _, step := range []func(context.Context) error{
		in.addService, in.installService, in.waitConfigured, in.pluginServer, in.checkServer,
	} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	if err := in.registerPlugin(ctx, in.serviceVersion); err != nil {
		return err
	}
	return in.checkInstall(ctx, before)
}

// register registers the plugin again, at the address the installed service has now.
func (in *installer) register(ctx context.Context) error {
	// The version of the service installed on the Supervisor, if it is.
	record, err := in.vc.API(ctx, http.MethodGet, in.servicePath(), nil)
	if err != nil {
		return err
	}
	value, _ := doc.Parse(record.Body)
	installed := doc.Text(doc.At(value, "current_version"))
	if installed == "" {
		return fmt.Errorf("the service is not installed on Supervisor %s", in.sup.Name)
	}
	for _, step := range []func(context.Context) error{in.oneSupervisor, in.supervisorLogin, in.pluginServer, in.checkServer} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	if yes, err := in.con.Ask(fmt.Sprintf("Register the vSphere Client plugin of %s %s, at https://%s, in vCenter %s?",
		product, installed, in.address, in.o.vcenter)); err != nil {
		return err
	} else if !yes {
		return errNothingChanged
	}
	return in.registerPlugin(ctx, installed)
}

// inVCenter is what vCenter has of VKS Terminal for vCenter.
type inVCenter struct {
	state, current string   // the service on the run's Supervisor, and its version there; both empty if it is not installed
	versions       []string // the versions of the service that vCenter has; none if it does not have the service
	plugin         any      // the plugin's registration; nil if there is none
}

// showVCenter says what vCenter has of VKS Terminal for vCenter: the service on each Supervisor,
// the service and its versions, and the plugin.
func (in *installer) showVCenter(ctx context.Context) (*inVCenter, error) {
	has := &inVCenter{}
	installed, record, err := in.vc.Exists(ctx, in.servicePath())
	if err != nil {
		return nil, err
	}
	if installed {
		// The installed service's state and version, from the answer that said it is there.
		value, _ := doc.Parse(record.Body)
		has.state, _ = doc.At(value, "config_status").(string)
		if has.state == "" {
			return nil, fmt.Errorf("vCenter's answer about the service is not one this installer knows: %s", record.Head(300))
		}
		if has.current = doc.Text(doc.At(value, "current_version")); has.current == "" {
			has.current = "?"
		}
		in.con.Info("Service: %s, version %s, on Supervisor %s", has.state, has.current, in.sup.Name)
	} else {
		in.con.Info("Service: not installed on Supervisor %s", in.sup.Name)
	}
	others, err := in.installedElsewhere(ctx)
	if err != nil {
		return nil, err
	}
	for _, other := range others {
		in.con.Note("also installed on Supervisor %s, which it does not support: one Supervisor per vCenter (--remove --supervisor %s)", other, other)
	}
	if len(others) == 0 && len(in.supervisors) > 1 {
		in.con.Note("not installed on any other Supervisor")
	}

	inCatalog, _, err := in.vc.Exists(ctx, catalogPath)
	if err != nil {
		return nil, err
	}
	if inCatalog {
		if has.versions, err = in.catalogVersions(ctx); err != nil {
			return nil, err
		}
		list := "none"
		if len(has.versions) > 0 {
			list = strings.Join(has.versions, ", ")
		}
		in.con.Info("In vCenter: the service %s, versions %s", serviceID, list)
	} else {
		in.con.Info("In vCenter: no service %s", serviceID)
	}

	if has.plugin, err = in.extension(ctx); err != nil {
		return nil, err
	}
	if has.plugin == nil {
		in.con.Info("Plugin: not registered")
	} else {
		in.con.Info("Plugin: registered, version %s, %s", doc.Text(doc.At(has.plugin, "version")), doc.Text(doc.At(has.plugin, "client", 0, "url")))
	}
	return has, nil
}

// status shows everything VKS Terminal for vCenter makes, wherever it is: on each Supervisor, in
// vCenter, the plugin, and every object in the service's vSphere Namespace.
func (in *installer) status(ctx context.Context) error {
	if _, err := in.showVCenter(ctx); err != nil {
		return err
	}
	if err := in.supervisorLogin(ctx); err != nil {
		return err
	}
	ns, err := in.serviceNamespace(ctx)
	if err != nil {
		return err
	}
	if ns == "" {
		in.con.Info("vSphere Namespace: none on Supervisor %s", in.sup.Name)
		return nil
	}
	service, ok := in.kube.Get(ctx, "/api/v1/namespaces/"+ns+"/services/"+serviceName)
	if !ok {
		return fmt.Errorf("could not read the service's address in %s: %s", ns, service.Why())
	}
	value, _ := doc.Parse(service.Body)
	address := doc.Text(doc.At(value, "status", "loadBalancer", "ingress", 0, "ip"))
	if address == "" {
		address = "none"
	}
	in.con.Info("vSphere Namespace %s, address %s", ns, address)
	if state, _ := in.namespaceNow(ctx, ns); state == namespaceGoing {
		in.con.Note("The Supervisor is deleting %s, with everything in it: until that has ended, vCenter refuses to install the service again", ns)
	}
	found, err := in.sweep(ctx, ns)
	if err != nil {
		return fmt.Errorf("could not list what is in %s: %v", ns, err)
	}
	in.show(ns, found)
	return nil
}

// catalogVersions is the versions of the service that vCenter has.
func (in *installer) catalogVersions(ctx context.Context) ([]string, error) {
	answer, err := in.vc.API(ctx, http.MethodGet, catalogPath+"/versions", nil)
	if err != nil {
		return nil, err
	}
	value, ok := doc.Parse(answer.Body)
	list, isList := value.([]any)
	if !answer.OK() || !ok || !isList {
		return nil, fmt.Errorf("could not read the service's versions in vCenter: HTTP %d %s", answer.Code, answer.Head(300))
	}
	var versions []string
	for _, item := range list {
		versions = append(versions, doc.Text(doc.At(item, "version")))
	}
	return versions, nil
}

// remove takes VKS Terminal for vCenter off the Supervisor, and out of vCenter with it if no other
// Supervisor has it; then checks everything again, and fails if anything is left.
func (in *installer) remove(ctx context.Context) error {
	if err := in.supervisorLogin(ctx); err != nil {
		return err
	}
	ns, err := in.serviceNamespace(ctx)
	if err != nil {
		return err
	}
	// Whether the service is installed here and elsewhere, asked before anything changes: an
	// answer that is neither "here" nor "not found" stops the run with nothing removed.
	installed, _, err := in.vc.Exists(ctx, in.servicePath())
	if err != nil {
		return err
	}
	others, err := in.installedElsewhere(ctx)
	if err != nil {
		return err
	}
	if !installed && ns == "" && len(others) > 0 {
		return fmt.Errorf("Supervisor %s does not have the service; Supervisor %s does. Nothing changed: pass --supervisor with that one.",
			in.sup.Name, strings.Join(others, ", "))
	}
	// The plugin and the service in vCenter serve every Supervisor: they go only with the last one.
	last := len(others) == 0
	shared := ""
	if last {
		shared = ", unregister its plugin"
		if !in.o.keepService {
			shared += ", then delete the service from vCenter"
		}
	}
	if yes, err := in.con.Ask(fmt.Sprintf("Remove %s from Supervisor %s: delete every user's toolbox pod, uninstall the service, "+
		"delete what is left of it in its vSphere Namespace%s?", product, in.sup.Name, shared)); err != nil {
		return err
	} else if !yes {
		return errNothingChanged
	}

	if last {
		registered, err := in.extension(ctx)
		if err != nil {
			return err
		}
		if registered != nil {
			in.con.Info("Unregistering the vSphere Client plugin")
			if err := in.unregisterPlugin(ctx); err != nil {
				return err
			}
		}
	}
	if installed {
		if ns != "" {
			in.con.Info("Deleting the toolbox pods in %s", ns)
			// So that the tokens in them go first; what fails here is tried again below.
			pods, _, _, _ := in.toolboxes(ctx, ns)
			for _, pod := range pods {
				in.kube.Call(ctx, http.MethodDelete, objectPath(nil, ns, pod))
			}
		}
		in.con.Info("Uninstalling the service from the Supervisor")
		uninstall, err := in.vc.API(ctx, http.MethodDelete, in.servicePath(), nil)
		if err != nil {
			return err
		}
		if !uninstall.OK() {
			return fmt.Errorf("vCenter refused the uninstall: %s", uninstall.Head(300))
		}
		gone := false
		for range 90 {
			there, _, err := in.vc.Exists(ctx, in.servicePath())
			if err != nil {
				return err
			}
			if gone = !there; gone {
				break
			}
			in.wait(10 * time.Second)
		}
		if !gone {
			return errors.New("the service is still on the Supervisor after 15 minutes")
		}
	}

	// What the Supervisor does with the service's vSphere Namespace now decides what can be left in
	// it: nothing, if it deletes it.
	var left []string
	var found *inventory
	state, why := namespaceGone, ""
	if ns != "" {
		state, why = in.namespaceAfterUninstall(ctx, ns, installed)
	}
	if ns != "" && state != namespaceGone {
		// The Supervisor keeps the vSphere Namespace, or has not finished with it: the server's own
		// objects go, and then anything else of VKS Terminal's that a sweep of every type finds there.
		in.con.Info("Deleting the server's certificate and key, and any toolbox pod left, from %s", ns)
		left = in.deleteObjects(ctx, ns, nil, "secrets/"+serviceName+"-tls", "configmaps/"+serviceName+"-certificate")
		in.con.Info("Checking every object in %s", ns)
		again := func() error {
			if found, err = in.sweep(ctx, ns); err != nil {
				return fmt.Errorf("could not list what is left in %s: %v. Run --remove again once it can.", ns, err)
			}
			return nil
		}
		if err := again(); err != nil {
			return err
		}
		if len(found.ours) > 0 {
			in.con.Info("Deleting what else is left of %s in %s", product, ns)
			left = in.deleteObjects(ctx, ns, found.types, found.ours...)
			if err := again(); err != nil {
				return err
			}
		}
		// What is left: what could not be deleted, with the reason, then what the sweep still finds.
		for _, object := range found.ours {
			if !slices.ContainsFunc(left, func(line string) bool { return strings.Contains(line, object+":") }) {
				left = append(left, object+": still there")
			}
		}
		for _, u := range found.unchecked {
			if u.product() {
				left = append(left, u.String()+" (could not be listed, so it could not be checked)")
			}
		}
		if state == namespaceGoing {
			left = append(left, fmt.Sprintf("the vSphere Namespace %s: the Supervisor is still deleting it, after %d minutes",
				ns, namespaceEndTries*5/60))
		}
	}
	if last {
		registered, err := in.extension(ctx)
		if err != nil {
			return err
		}
		if registered != nil {
			left = append(left, "the vSphere Client plugin "+extensionKey+": still registered")
		}
		if !in.o.keepService {
			inCatalog, _, err := in.vc.Exists(ctx, catalogPath)
			if err != nil {
				return err
			}
			if inCatalog {
				stays, err := in.deleteFromCatalog(ctx)
				if err != nil {
					return err
				}
				if stays {
					left = append(left, "the service "+serviceID+" in vCenter: still there")
				}
			}
		} else {
			in.con.Note("--keep-service: vCenter keeps the service %s and its versions", serviceID)
		}
	} else {
		for _, other := range others {
			left = append(left, fmt.Sprintf("the service on Supervisor %s: remove it there with --remove --supervisor %s "+
				"(until then, the plugin and the service in vCenter stay, for it)", other, other))
		}
	}
	switch {
	case ns == "":
	case state == namespaceGone:
		in.con.Note("The Supervisor has deleted the service's vSphere Namespace, %s, with everything in it", ns)
	case state == namespaceThere:
		in.con.Note("The Supervisor keeps the service's vSphere Namespace, %s", ns)
	case state == namespaceUnknown:
		in.con.Note("The Supervisor did not say whether it keeps the service's vSphere Namespace, %s: %s", ns, why)
	}
	if found != nil {
		if len(found.vcenters) > 0 {
			in.con.Note("%s", vcentersHeading(ns))
			for _, object := range found.vcenters {
				in.con.Note("  %s", object)
			}
		}
		if len(found.theirs) > 0 {
			in.con.Note("Left alone in %s, as not VKS Terminal's (the Supervisor's, or someone else's):", ns)
			for _, object := range found.theirs {
				in.con.Note("  %s", object)
			}
		}
		if others := slices.DeleteFunc(slices.Clone(found.unchecked), unchecked.product); len(others) > 0 {
			in.con.Note("Types that could not be listed in %s, which VKS Terminal does not make:", ns)
			for _, u := range others {
				in.con.Note("  %s", u)
			}
		}
	}
	if len(left) > 0 {
		in.con.Info("Not everything is removed. Left:")
		for _, line := range left {
			in.con.Note("%s", line)
		}
		return errors.New("could not remove everything (a toolbox pod can still hold its user's tokens): once the cause is " +
			"fixed, or the Supervisor answers again, run --remove again")
	}
	switch {
	case ns == "":
		in.con.Info("Removed: nothing of %s is left in vCenter", product)
	case found == nil:
		in.con.Info("Removed: nothing of %s is left in vCenter or on Supervisor %s", product, in.sup.Name)
	case len(found.vcenters) > 0:
		in.con.Info("Removed: nothing of %s is left in vCenter or on Supervisor %s, and in %s only what vCenter made for the service",
			product, in.sup.Name, ns)
	default:
		in.con.Info("Removed: nothing of %s is left in vCenter, on Supervisor %s or in %s", product, in.sup.Name, ns)
	}
	return nil
}

// deleteFromCatalog deletes the service and its versions from vCenter. stays is whether vCenter
// has it still.
func (in *installer) deleteFromCatalog(ctx context.Context) (stays bool, err error) {
	in.con.Info("Deleting the service from vCenter")
	// A version, and the service, can be deleted once deactivated; one that is deactivated already
	// refuses that, which does not matter.
	drop := func(path, refusal string) error {
		if _, err := in.vc.API(ctx, http.MethodPatch, path+"?action=deactivate", nil); err != nil {
			return err
		}
		deleted, err := in.vc.API(ctx, http.MethodDelete, path, nil)
		if err != nil {
			return err
		}
		if !deleted.OK() {
			return fmt.Errorf("%s: %s", refusal, deleted.Head(300))
		}
		return nil
	}
	versions, _ := in.catalogVersions(ctx)
	for _, v := range versions {
		if v == "" {
			continue
		}
		if err := drop(catalogPath+"/versions/"+url.PathEscape(v), "vCenter refused to delete version "+v); err != nil {
			return false, err
		}
	}
	if err := drop(catalogPath, "vCenter refused to delete the service"); err != nil {
		return false, err
	}
	stays, _, err = in.vc.Exists(ctx, catalogPath)
	return stays, err
}
