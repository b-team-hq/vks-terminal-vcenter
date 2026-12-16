// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/console"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/kube"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/trust"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/vsphere"
)

// How long a call may take: to vCenter, to the Supervisor, and to see whether a server answers.
const (
	vcenterTime    = 2 * time.Minute
	supervisorTime = time.Minute
	probeTime      = 30 * time.Second
)

// installer is one run.
type installer struct {
	o        *options
	con      *console.Console
	stdout   io.Writer // what the run was asked for: the --status report, and the closing line of an install or a remove
	password string
	dialer   *trust.Dialer
	wait     func(time.Duration)

	// What a run that stops now leaves undone, once it has changed something, and what that is
	// from an install's first change on. Whatever ends the run says the first: a signal too.
	mu         sync.Mutex
	unfinished string
	pending    string
	again      bool // this install applies the version the Supervisor has already

	// The Supervisor Service file to install, and the version of the service in it.
	pkg            []byte
	serviceVersion string

	vc          *vsphere.Client
	supervisors []vsphere.Supervisor // all of vCenter's
	sup         vsphere.Supervisor   // the one this run is about
	trusted     string               // vCenter's trusted roots, PEM
	kube        *kube.Client

	// The plugin server: its vSphere Namespace, its address, and the certificate it published.
	ns, address string
	server      *x509.Certificate
	serverPEM   string
}

// The service's paths in vCenter's REST API: on the Supervisor, and in vCenter.
func (in *installer) servicePath() string { return servicePathOn(in.sup.ID) }

func servicePathOn(supervisor string) string {
	return "/vcenter/namespace-management/supervisors/" + url.PathEscape(supervisor) + "/supervisor-services/" + serviceID
}

const catalogPath = "/vcenter/namespace-management/supervisor-services/" + serviceID

// run does what was asked.
func (in *installer) run(ctx context.Context) error {
	if err := in.o.check(in.con, in.dialer); err != nil {
		return err
	}
	if in.o.mode == "install" {
		if err := in.loadPackage(ctx); err != nil {
			return err
		}
	}
	if err := in.trustVCenter(ctx); err != nil {
		return err
	}
	if err := in.login(ctx); err != nil {
		return err
	}
	if err := in.findSupervisor(ctx); err != nil {
		return err
	}
	var err error
	if in.trusted, err = in.vc.TrustedRoots(ctx); err != nil {
		return err
	}
	switch in.o.mode {
	case "install":
		return in.install(ctx)
	case "register":
		return in.register(ctx)
	case "status":
		return in.status(ctx)
	default:
		return in.remove(ctx)
	}
}

// signOut ends the run's vCenter sessions, if it has any.
func (in *installer) signOut() { in.vc.Logout() }

// --- Trust: --ca, this machine's CAs, or the root CA in vCenter's own CA list --------------------

// trustVCenter settles what verifies vCenter's certificate, and makes the client that does.
func (in *installer) trustVCenter(ctx context.Context) error {
	address := "https://" + in.o.vcenter + "/"
	host, port, _ := strings.Cut(in.o.vcenter, ":")
	if port == "" {
		port = "443"
	}
	config, from := trust.System(), ""
	switch {
	case in.o.cas != nil:
		config, from = trust.Only(in.o.cas), "the CA in "+in.o.ca
	case !in.verifies(ctx, address, config):
		sent, err := in.dialer.Sent(ctx, address, probeTime)
		if err != nil {
			return fmt.Errorf("could not connect to %s:%s, or read its certificate", host, port)
		}
		list, err := in.caList(ctx) // not verified: the question below is the check
		if err != nil {
			return err
		}
		root := trust.Signer(sent, list)
		if root == nil {
			return errors.New("this machine does not trust vCenter's certificate, and no CA in vCenter's CA list signs it: pass the CA with --ca FILE")
		}
		if err := in.trustCA(root, "vCenter", host, "Trust this CA for vCenter?"); err != nil {
			return err
		}
		config, from = trust.Only([]*x509.Certificate{root}), "that CA"
	}
	if from != "" && !in.verifies(ctx, address, config) {
		return fmt.Errorf("vCenter's certificate does not verify with %s", from)
	}
	in.vc.Host, in.vc.HTTP = in.o.vcenter, in.dialer.Client(config, vcenterTime)
	return nil
}

// verifies is whether the server at address answers with a certificate that config verifies.
func (in *installer) verifies(ctx context.Context, address string, config *tls.Config) bool {
	client := in.dialer.Client(config, probeTime)
	defer client.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return false
	}
	answer, err := client.Do(request)
	if err != nil {
		return false
	}
	answer.Body.Close()
	return true
}

// caList is the CA certificates in vCenter's CA list (certs/download.zip, which needs no login),
// downloaded without verifying vCenter: they are candidates to show, not CAs to trust.
func (in *installer) caList(ctx context.Context) ([]*x509.Certificate, error) {
	address := "https://" + in.o.vcenter + "/certs/download.zip"
	failed := fmt.Errorf("could not download vCenter's CA list (%s)", address)
	client := in.dialer.Client(&tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}, time.Minute)
	defer client.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, failed
	}
	answer, err := client.Do(request)
	if err != nil {
		return nil, failed
	}
	if answer.StatusCode/100 != 2 {
		answer.Body.Close()
		return nil, failed
	}
	const most = 1000000 // bytes: of the list, and of each file in it
	list, err := trust.Read(answer, most)
	if err != nil {
		return nil, failed
	}
	var cas []*x509.Certificate
	if files, err := zip.NewReader(bytes.NewReader(list), int64(len(list))); err == nil {
		for _, file := range files.File {
			if !strings.HasPrefix(file.Name, "certs/lin/") || !strings.HasSuffix(file.Name, ".0") {
				continue
			}
			if text, err := file.Open(); err == nil {
				pem, _ := io.ReadAll(io.LimitReader(text, most))
				text.Close()
				cas = append(cas, trust.Certificates(pem)...)
			}
		}
	}
	if len(cas) == 0 {
		return nil, errors.New("vCenter's CA list has no CA certificates")
	}
	return cas, nil
}

// trustCA asks whether to trust root, shown with its name and SHA-256 fingerprint: what is shown
// is what is trusted. --yes does not answer it.
func (in *installer) trustCA(root *x509.Certificate, what, host, question string) error {
	name, fingerprint := trust.Subject(root), trust.Fingerprint(root)
	if !in.con.HasTerminal() {
		return fmt.Errorf("%s's root CA is %s, SHA-256 fingerprint %s. Once you have checked that, pass the CA with --ca FILE, or answer in a terminal.", what, name, fingerprint)
	}
	in.con.Say(what+"'s certificate is signed by this root CA:", "  "+name, "  SHA-256 fingerprint "+fingerprint,
		"Check the fingerprint against the CA your browser shows for "+host+", or ask whoever runs your CA.")
	if yes, err := in.con.Confirm(question); err != nil {
		return err
	} else if !yes {
		return errors.New("CA not trusted: pass it with --ca FILE")
	}
	return nil
}

// --- vCenter --------------------------------------------------------------------------------------

func (in *installer) login(ctx context.Context) error {
	if in.password == "" {
		var err error
		if in.password, err = in.con.AskHidden("Password for "+in.o.user+" (hidden)", "set VSPHERE_PASSWORD"); err != nil {
			return err
		}
	}
	if in.password == "" {
		return errors.New("no password")
	}
	in.con.Info("Signing in to vCenter %s as %s", in.o.vcenter, in.o.user)
	return in.vc.Login(ctx, in.o.user, in.password)
}

// findSupervisor settles which Supervisor the run is about: the one named, the only one, the one
// that has the service (to show or remove it), or the one asked for.
func (in *installer) findSupervisor(ctx context.Context) error {
	all, err := in.vc.Supervisors(ctx)
	if err != nil {
		return err
	}
	in.supervisors = all
	names := make([]string, len(all))
	for i, s := range all {
		names[i] = s.Name
	}
	wanted := in.o.supervisor
	// To show or remove the service, the Supervisor that has it, if it is the only one.
	if wanted == "" && len(all) > 1 && in.o.mode != "install" {
		with, err := in.installedElsewhere(ctx)
		if err != nil {
			return err
		}
		if len(with) == 1 {
			wanted = with[0]
			in.con.Note("Supervisor %s has the service", wanted)
		}
	}
	if wanted == "" && len(all) > 1 {
		if wanted, err = in.con.AskFor("vCenter has more than one Supervisor. Which one ("+strings.Join(names, ", ")+")", "pass --supervisor NAME"); err != nil {
			return err
		}
	}
	var matches []vsphere.Supervisor
	for _, s := range all {
		if wanted == "" || s.ID == wanted || s.Name == wanted {
			matches = append(matches, s)
		}
	}
	if len(matches) != 1 {
		has := "none"
		if len(names) > 0 {
			has = strings.Join(names, ", ")
		}
		if wanted != "" {
			wanted += " "
		}
		return fmt.Errorf("vCenter has no Supervisor %s(it has: %s)", wanted, has)
	}
	in.sup = matches[0]
	if in.sup.Endpoint == "" {
		return fmt.Errorf("Supervisor %s has no API endpoint yet", in.sup.Name)
	}
	in.con.Note("Supervisor %s (%s), API endpoint %s", in.sup.Name, in.sup.ID, in.sup.Endpoint)
	return nil
}

// installedElsewhere is the names of the Supervisors, other than the run's, that have the service
// installed. VKS Terminal for vCenter runs on one Supervisor per vCenter: its plugin is one per
// vCenter, and points at one server. It fails if vCenter cannot say for one of them: that is not
// proof that it has none.
func (in *installer) installedElsewhere(ctx context.Context) ([]string, error) {
	var names []string
	for _, s := range in.supervisors {
		if s.ID == in.sup.ID {
			continue
		}
		has, _, err := in.vc.Exists(ctx, servicePathOn(s.ID))
		if err != nil {
			return nil, err
		}
		if has {
			names = append(names, s.Name)
		}
	}
	return names, nil
}

// oneSupervisor ends the run, with nothing changed, if another Supervisor has the service.
func (in *installer) oneSupervisor(ctx context.Context) error {
	others, err := in.installedElsewhere(ctx)
	if err != nil {
		return err
	}
	if len(others) > 0 {
		return fmt.Errorf("Supervisor %s has %s already, and it runs on one Supervisor per vCenter: its plugin is one per vCenter, "+
			"and points at one server. Nothing changed. To move it, run --remove there first.", strings.Join(others, ", "), product)
	}
	return nil
}

// supervisorLogin signs the administrator in to the Supervisor's Kubernetes API (proxied on its
// endpoint's port 443, which vCenter's roots verify, and nothing else does).
func (in *installer) supervisorLogin(ctx context.Context) error {
	client := in.dialer.Client(trust.Only(trust.Certificates([]byte(in.trusted))), supervisorTime)
	var err error
	in.kube, err = kube.Login(ctx, client, in.sup.Endpoint, in.o.user, in.password)
	return err
}

// leaves sets what a run that stops now leaves undone: nothing, once the run says so itself.
func (in *installer) leaves(format string, a ...any) {
	in.mu.Lock()
	in.unfinished = fmt.Sprintf(format, a...)
	in.mu.Unlock()
}

// changing is called before each change an install makes to vCenter: from the first one on, a run
// that stops leaves the install unfinished.
func (in *installer) changing() {
	in.mu.Lock()
	if in.pending != "" {
		in.unfinished, in.pending = in.pending, ""
	}
	in.mu.Unlock()
}

// sayUnfinished says, as a run that failed or was stopped ends, what it leaves and what to run.
func (in *installer) sayUnfinished(to io.Writer) {
	in.mu.Lock()
	left := in.unfinished
	in.mu.Unlock()
	if left != "" {
		fmt.Fprintf(to, "%s: %s: run this again\n", me, left)
	}
}

// head is the first n bytes of text, for an error.
func head(text []byte, n int) string {
	if len(text) > n {
		text = text[:n]
	}
	return string(text)
}
