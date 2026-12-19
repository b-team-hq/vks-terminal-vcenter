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

	// The Supervisor Service file to install, and the version of the service in it; and the file
	// that vCenter has for that version, which is what the Supervisor installs: this run's if it
	// added the version, the one that was there if not, and nothing if that one could not be read.
	pkg            []byte
	serviceVersion string
	catalog        []byte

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
	if err := in.reach(ctx); err != nil {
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
		with, err := in.withService(ctx)
		if err != nil {
			return err
		}
		if len(with) == 1 {
			wanted = with[0].ID
			in.con.Note("Supervisor %s has the service", with[0].Name)
		}
	}
	if wanted == "" && len(all) > 1 {
		if wanted, err = in.con.AskFor("vCenter has more than one Supervisor. Which one ("+strings.Join(names, ", ")+")", "pass --supervisor NAME"); err != nil {
			return err
		}
	}
	switch {
	case wanted != "":
		if in.sup, err = pick(all, wanted); err != nil {
			return err
		}
	case len(all) == 1:
		in.sup = all[0]
	case len(all) == 0:
		return errors.New("vCenter has no Supervisor")
	default:
		// An answer that names none is not one that names them all: a run is about one Supervisor.
		return fmt.Errorf("no Supervisor was named: pass --supervisor NAME (vCenter has: %s)", strings.Join(names, ", "))
	}
	if in.sup.Endpoint == "" {
		return fmt.Errorf("Supervisor %s has no API endpoint yet", in.sup.Name)
	}
	in.con.Note("Supervisor %s (%s), API endpoint %s", in.sup.Name, in.sup.ID, in.sup.Endpoint)
	return nil
}

// pick is the one Supervisor that wanted names, by its ID or by its name. A name that more than
// one has is refused: the ID tells them apart.
func pick(all []vsphere.Supervisor, wanted string) (vsphere.Supervisor, error) {
	var named []vsphere.Supervisor
	for _, s := range all {
		if s.ID == wanted {
			return s, nil
		}
		if s.Name == wanted {
			named = append(named, s)
		}
	}
	switch len(named) {
	case 1:
		return named[0], nil
	case 0:
		has := make([]string, len(all))
		for i, s := range all {
			has[i] = s.Name
		}
		if len(has) == 0 {
			has = []string{"none"}
		}
		return vsphere.Supervisor{}, fmt.Errorf("vCenter has no Supervisor %s (it has: %s)", wanted, strings.Join(has, ", "))
	}
	ids := make([]string, len(named))
	for i, s := range named {
		ids[i] = s.ID
	}
	return vsphere.Supervisor{}, fmt.Errorf("vCenter has %d Supervisors named %s: pass --supervisor with the ID of one (%s)", len(named), wanted, strings.Join(ids, ", "))
}

// withService is the Supervisors, other than the run's, that have the service installed. It fails
// if vCenter cannot say for one of them: that is not proof that it has none.
func (in *installer) withService(ctx context.Context) ([]vsphere.Supervisor, error) {
	var with []vsphere.Supervisor
	for _, s := range in.supervisors {
		if s.ID == in.sup.ID {
			continue
		}
		has, _, err := in.vc.Exists(ctx, servicePathOn(s.ID))
		if err != nil {
			return nil, err
		}
		if has {
			with = append(with, s)
		}
	}
	return with, nil
}

// installedElsewhere is the names of the Supervisors, other than the run's, that have the service
// installed. VKS Terminal for vCenter runs on one Supervisor per vCenter: its plugin is one per
// vCenter, and points at one server.
func (in *installer) installedElsewhere(ctx context.Context) ([]string, error) {
	with, err := in.withService(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, s := range with {
		names = append(names, s.Name)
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
// endpoint's port 443, which vCenter's roots verify, and the CAs of --supervisor-ca if there are
// any, and nothing else does), where reach settled that it is reached.
func (in *installer) supervisorLogin(ctx context.Context) error {
	client := in.dialer.Client(trust.Only(in.supervisorRoots()), supervisorTime)
	var err error
	in.kube, err = kube.Login(ctx, client, in.supervisorAt(), in.o.user, in.password)
	if err != nil && in.kube == nil && in.o.supervisorAddress == "" && strings.Contains(err.Error(), "could not reach the Supervisor") {
		return fmt.Errorf("%w. If its API endpoint has a DNS name, and a certificate for that name alone or from another CA than vCenter's, "+
			"pass --supervisor-address NAME, and --supervisor-ca FILE for the CA", err)
	}
	return err
}

// poll calls check until it says yes or fails, tries times at most, pause apart: and for no longer
// than those pauses add up to, so that a check that takes long itself, as a call to a server that
// is slow to answer does, counts against the limit. It is false if the limit came first.
func (in *installer) poll(ctx context.Context, tries int, pause time.Duration, check func() (bool, error)) (bool, error) {
	end := time.Now().Add(time.Duration(tries) * pause)
	for {
		ok, err := check()
		if ok || err != nil {
			return ok, err
		}
		if tries--; tries <= 0 || ctx.Err() != nil || !time.Now().Before(end) {
			return false, nil
		}
		in.wait(pause)
	}
}

// retries counts the tries of something that is tried again: tries times at most, and for no
// longer than their pauses add up to, from the first one on.
type retries struct {
	tries int
	pause time.Duration
	n     int // how many so far
	end   time.Time
}

// again counts one more try, and is whether there may be one.
func (r *retries) again() bool {
	if r.n == 0 {
		r.end = time.Now().Add(time.Duration(r.tries) * r.pause)
	}
	if r.n >= r.tries || !time.Now().Before(r.end) {
		return false
	}
	r.n++
	return true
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
