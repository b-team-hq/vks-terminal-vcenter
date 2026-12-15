// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/doc"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/trust"
)

// --- The plugin: its server on the Supervisor, and its registration in vCenter --------------------

// pluginServer finds the plugin server: its vSphere Namespace, its address, and its certificate,
// as it published it in its vSphere Namespace. It waits ten minutes for them.
func (in *installer) pluginServer(ctx context.Context) error {
	in.con.Info("Finding the plugin server")
	in.ns, in.address, in.serverPEM = "", "", ""
	for range 60 {
		var err error
		if in.ns, err = in.serviceNamespace(ctx); err != nil {
			return err
		}
		if in.ns != "" {
			in.address = ""
			if service, ok := in.kube.Get(ctx, "/api/v1/namespaces/"+in.ns+"/services/"+serviceName); ok {
				value, _ := doc.Parse(service.Body)
				ingress := doc.At(value, "status", "loadBalancer", "ingress", 0)
				if in.address = doc.Text(doc.At(ingress, "ip")); in.address == "" {
					in.address = doc.Text(doc.At(ingress, "hostname"))
				}
			}
			in.serverPEM = ""
			if published, ok := in.kube.Get(ctx, "/api/v1/namespaces/"+in.ns+"/configmaps/"+serviceName+"-certificate"); ok {
				value, _ := doc.Parse(published.Body)
				in.serverPEM = doc.Text(doc.At(value, "data", "tls.crt"))
			}
			if in.address != "" && strings.Contains(in.serverPEM, "BEGIN CERTIFICATE") {
				break
			}
		}
		in.wait(10 * time.Second)
	}
	switch {
	case in.ns == "":
		return fmt.Errorf("the service has no vSphere Namespace (%s…) on the Supervisor", namespacePrefix)
	case in.address == "":
		return fmt.Errorf("Service %s in %s has no load balancer address after 10 minutes", serviceName, in.ns)
	case !strings.Contains(in.serverPEM, "BEGIN CERTIFICATE"):
		return fmt.Errorf("the server in %s has not published its certificate (is it running?)", in.ns)
	}
	published := trust.Certificates([]byte(in.serverPEM))
	if len(published) == 0 {
		return fmt.Errorf("the certificate the server in %s published cannot be read", in.ns)
	}
	in.server = published[0]
	in.con.Note("vSphere Namespace %s, address %s, certificate %s", in.ns, in.address, trust.Fingerprint(in.server))
	return nil
}

// manifestAddress is where the plugin server serves the plugin's manifest.
func (in *installer) manifestAddress() string { return "https://" + in.address + "/plugin.json" }

// checkServer checks that the plugin server answers with the certificate it published.
func (in *installer) checkServer(ctx context.Context) error {
	address := in.manifestAddress()
	client := in.dialer.Client(trust.Pinned(in.server), probeTime)
	defer client.CloseIdleConnections()
	var manifest []byte
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err == nil {
		var answer *http.Response
		if answer, err = client.Do(request); err == nil {
			manifest, err = trust.Read(answer, 1<<20)
		}
	}
	if err != nil {
		return fmt.Errorf("%s did not answer with the server's certificate", address)
	}
	value, _ := doc.Parse(manifest)
	if version := doc.At(value, "manifestVersion"); version == nil || version == false {
		return fmt.Errorf("%s is not a plugin manifest", address)
	}
	return nil
}

// extension is the plugin's registration in vCenter, or nil if there is none.
func (in *installer) extension(ctx context.Context) (any, error) {
	// For none, vCenter answers FindExtension with an empty body.
	answer, err := in.vc.VIM(ctx, "ExtensionManager", "FindExtension", map[string]string{"extensionKey": extensionKey})
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(answer)) == 0 {
		return nil, nil
	}
	value, ok := doc.Parse(answer)
	if !ok {
		return nil, fmt.Errorf("vCenter's answer about the plugin is not one this installer knows: %s", head(answer, 300))
	}
	return value, nil
}

var numericVersion = regexp.MustCompile(`^[0-9].*[.][0-9].*[.][0-9]`)

// pluginVersion is the version that the plugin of a version of the service registers with. The
// vSphere Client deploys only plugins with a numeric version: a pre-release, such as 1.2.0-rc.1,
// registers as 1.2.0. ok is false if the service's version gives none.
func pluginVersion(serviceVersion string) (v string, ok bool) {
	v = serviceVersion
	if at := strings.IndexAny(v, "-+"); at >= 0 {
		v = v[:at]
	}
	return v, numericVersion.MatchString(v)
}

// registerPlugin registers (or updates) the vSphere Client plugin, at the plugin server.
func (in *installer) registerPlugin(ctx context.Context, serviceVersion string) error {
	v, ok := pluginVersion(serviceVersion)
	if !ok {
		return fmt.Errorf("cannot make a plugin version of %s", serviceVersion)
	}
	address := in.manifestAddress()
	registered, err := in.extension(ctx)
	if err != nil {
		return err
	}
	method := "RegisterExtension"
	if registered != nil {
		method = "UpdateExtension"
	}
	in.con.Info("Registering the vSphere Client plugin (%s), version %s, at %s", method, v, address)

	type description struct {
		Type    string `json:"_typeName"`
		Label   string `json:"label"`
		Summary string `json:"summary"`
	}
	type client struct {
		Type        string      `json:"_typeName"`
		Version     string      `json:"version"`
		Description description `json:"description"`
		Company     string      `json:"company"`
		Kind        string      `json:"type"`
		URL         string      `json:"url"`
	}
	type server struct {
		Type        string      `json:"_typeName"`
		URL         string      `json:"url"`
		Description description `json:"description"`
		Company     string      `json:"company"`
		Kind        string      `json:"type"`
		AdminEmail  []string    `json:"adminEmail"`
		Certificate string      `json:"serverCertificate"`
	}
	type extension struct {
		Type        string      `json:"_typeName"`
		Key         string      `json:"key"`
		Version     string      `json:"version"`
		Description description `json:"description"`
		Company     string      `json:"company"`
		Heartbeat   string      `json:"lastHeartbeatTime"`
		Shown       bool        `json:"shownInSolutionManager"`
		Client      []client    `json:"client"`
		Server      []server    `json:"server"`
	}
	const company = "VKS Terminal"
	d := description{"Description", "VKS Terminal", "A terminal with kubectl and k9s, acting as the signed-in vSphere administrator"}
	_, err = in.vc.VIM(ctx, "ExtensionManager", method, map[string]any{"extension": extension{
		Type: "Extension", Key: extensionKey, Version: v, Description: d, Company: company,
		Heartbeat: time.Now().UTC().Format("2006-01-02T15:04:05Z"), Shown: false,
		Client: []client{{"ExtensionClientInfo", v, d, company, "vsphere-client-remote", address}},
		Server: []server{{"ExtensionServerInfo", address, d, company, "HTTPS", []string{"noreply@github.com"}, in.serverPEM + "\n"}},
	}})
	if err != nil {
		return err
	}
	in.con.Note("registered: reload the vSphere Client; VKS Terminal is in its main menu")
	return nil
}

// unregisterPlugin takes the plugin's registration out of vCenter.
func (in *installer) unregisterPlugin(ctx context.Context) error {
	_, err := in.vc.VIM(ctx, "ExtensionManager", "UnregisterExtension", map[string]string{"extensionKey": extensionKey})
	return err
}
