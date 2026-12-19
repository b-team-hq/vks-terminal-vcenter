// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/console"
	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/trust"
)

const usage = `usage: install-vks-terminal [options] [--install]
       install-vks-terminal [options] --register | --status | --remove [--keep-service]
       install-vks-terminal --version | --licenses

  --install               add the Supervisor Service to vCenter, install or upgrade it on the
                          Supervisor, and register the vSphere Client plugin (the default)
  --register              register the plugin again, e.g. after the service's address changed
  --status                show everything it has: the service on each Supervisor and in vCenter,
                          the plugin, and every object in the service's vSphere Namespace
  --remove                unregister the plugin, delete every user's toolbox pod, with the files in
                          it, uninstall the service, and wait until the Supervisor has deleted its
                          vSphere Namespace (where that stays, delete what there is shown to be its
                          own); then delete the service from vCenter. It checks it all again, and
                          fails if anything is left
  --keep-service          with --remove: keep the service and its versions in vCenter

  --vcenter HOST          vCenter, as its certificate names it, e.g. vcenter.example.com (default:
                          asked)
  --user USER             vSphere user (default: VSPHERE_USER, or asked); the password is
                          VSPHERE_PASSWORD, or asked
  --supervisor NAME       the Supervisor, by its name or its ID, if vCenter has more than one
                          (default: the one that has the service, or asked). It runs on one
                          Supervisor per vCenter
  --ca FILE               the PEM CA that signs vCenter's certificate (default: this machine's CAs,
                          or vCenter's own root CA once you have checked its fingerprint)
  --resolve HOST:443:IP   connect to IP for HOST, for a name this machine cannot resolve
  --files DIR             supervisor-service.yaml from DIR (default: this release's, checked
                          against its SHA256SUMS)
  --registry REGISTRY     a private registry with a copy of this release (see docs/air-gap.md),
                          such as registry.example.com: the server's and the toolbox's images come
                          from REGISTRY/<path> instead of ghcr.io/<owner>/<path>, same digests
  --vcenter-address ADDR  an address for the server to reach vCenter at, if the Supervisor cannot
                          resolve vCenter's name
  --supervisor-address NAME
                          the name at which to reach the Supervisor's API endpoint, where its
                          certificate is for a DNS name alone, as one from a public CA is (vCenter:
                          the Supervisor's API server DNS names, and its Workload Platform
                          Management certificate). This installer signs in to the Supervisor
                          there, and the server signs its users in there (default: the endpoint's
                          address as vCenter has it)
  --supervisor-ca FILE    CA certificates, as PEM, that verify the Supervisor's API endpoint
                          besides vCenter's trusted roots: for an endpoint whose certificate is
                          from a CA that vCenter does not list (default: vCenter's roots alone)
  --privilege PRIVILEGE   the vCenter privilege users need (default Namespaces.Manage)
  --toolbox-image IMAGE   the users' toolbox image, by digest (default: the service's)
  --idle-sign-out MINUTES sign out a user who has not opened a terminal or typed in one for this
                          long, removing their tokens from their toolbox pod; 0 never (default 60)
  --reset-settings        on an upgrade, use only this run's options and the new version's defaults
                          (without it, --vcenter-address, --supervisor-address, --supervisor-ca,
                          --privilege, --idle-sign-out and a --toolbox-image from another
                          repository, given at the last install or upgrade, are kept unless given
                          again)
  --yes                   answer yes to every question, except whether to trust a CA

  --version               this installer's version
  --licenses              the licences of what is in this installer
`

// options is what the command line asks for.
type options struct {
	mode string // install, register, status or remove

	vcenter, supervisor, user string
	ca, files, registry       string
	resolves                  []string

	vcAddress, privilege, toolboxImage, idle string
	keepService, resetSettings, yes          bool
	// Where the Supervisor is reached, if not at its endpoint as vCenter has it, and the file of
	// CAs that verify it there besides vCenter's (supervisor.go). supervisorCAs is what the file
	// holds, or what the last install kept, as PEM.
	supervisorAddress, supervisorCA string
	supervisorCAs                   string

	// cas is the certificates in the file --ca names.
	cas []*x509.Certificate
}

// What a command line can ask for instead of a run.
var (
	errHelp     = errors.New("--help")
	errUsage    = errors.New("usage")
	errVersion  = errors.New("--version")
	errLicenses = errors.New("--licenses")
)

// parse reads the command line. Its error is one of the four above, or what is wrong with it.
func parse(args []string) (*options, error) {
	o := &options{user: os.Getenv("VSPHERE_USER")}
	for i := 0; i < len(args); i++ {
		name := args[i]
		// value is the option's value: the next argument.
		value := func() (string, error) {
			if i+1 >= len(args) || args[i+1] == "" || args[i+1] == "-" {
				return "", fmt.Errorf("%s needs a value", name)
			}
			i++
			return args[i], nil
		}
		var into *string
		switch name {
		case "--vcenter":
			into = &o.vcenter
		case "--user":
			into = &o.user
		case "--supervisor":
			into = &o.supervisor
		case "--ca":
			into = &o.ca
		case "--files":
			into = &o.files
		case "--registry":
			into = &o.registry
		case "--vcenter-address":
			into = &o.vcAddress
		case "--supervisor-address":
			into = &o.supervisorAddress
		case "--supervisor-ca":
			into = &o.supervisorCA
		case "--privilege":
			into = &o.privilege
		case "--toolbox-image":
			into = &o.toolboxImage
		case "--idle-sign-out":
			into = &o.idle
		case "--resolve":
			v, err := value()
			if err != nil {
				return nil, err
			}
			o.resolves = append(o.resolves, v)
		case "--keep-service":
			o.keepService = true
		case "--reset-settings":
			o.resetSettings = true
		case "--yes":
			o.yes = true
		case "--install", "--register", "--status", "--remove":
			if mode := strings.TrimPrefix(name, "--"); o.mode == "" || o.mode == mode {
				o.mode = mode
			} else {
				return nil, errors.New("one of --install, --register, --status, --remove")
			}
		case "-h", "--help":
			return nil, errHelp
		case "--version":
			return nil, errVersion
		case "--licenses":
			return nil, errLicenses
		default:
			return nil, errUsage
		}
		if into != nil {
			v, err := value()
			if err != nil {
				return nil, err
			}
			*into = v
		}
	}
	o.files = strings.TrimSuffix(o.files, "/")
	o.registry = strings.TrimSuffix(o.registry, "/")
	return o, nil
}

var (
	minutes      = regexp.MustCompile(`^[0-9]{1,3}$`)
	digest       = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
	hostName     = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]+)?$`)
	registryName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?(:[0-9]+)?(/[a-z0-9]+([._-][a-z0-9]+)*)*$`)
)

// check completes the options, asking for vCenter and the user if they were not given, and
// refuses what cannot work, before anything connects.
func (o *options) check(con *console.Console, dialer *trust.Dialer) error {
	if o.mode == "" {
		o.mode = "install"
		con.Info("Installing %s (--status, --register and --remove do the rest; --help lists every option)", product)
	}
	if o.keepService && o.mode != "remove" {
		return errors.New("--keep-service goes with --remove")
	}
	if o.resetSettings && o.mode != "install" {
		return errors.New("--reset-settings goes with --install")
	}
	if o.idle != "" {
		if n, _ := strconv.Atoi(o.idle); !minutes.MatchString(o.idle) || n > 600 {
			return errors.New("--idle-sign-out takes minutes, 0 to 600")
		}
	}
	if o.toolboxImage != "" && !digest.MatchString(o.toolboxImage) {
		return fmt.Errorf("--toolbox-image %s has no digest. Users' tokens go into pods of this image, so whoever "+
			"can move its tag could change them: pin it as IMAGE@sha256:DIGEST.", o.toolboxImage)
	}
	for _, r := range o.resolves {
		if err := dialer.Resolve(r); err != nil {
			return err
		}
	}
	if o.vcenter == "" {
		var err error
		if o.vcenter, err = con.AskFor("vCenter's address (e.g. vcenter.example.com)", "pass --vcenter HOST"); err != nil {
			return err
		}
	}
	o.vcenter = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, o.vcenter)
	o.vcenter = strings.TrimSuffix(strings.TrimPrefix(o.vcenter, "https://"), "/")
	if !hostName.MatchString(o.vcenter) {
		return errors.New("vCenter's address must be a host name, e.g. vcenter.example.com")
	}
	if o.ca != "" {
		text, _ := os.ReadFile(o.ca)
		if o.cas = trust.Certificates(text); len(o.cas) == 0 {
			return fmt.Errorf("--ca %s is not a PEM certificate file", o.ca)
		}
	}
	if o.supervisorAddress != "" && !hostName.MatchString(o.supervisorAddress) {
		return errors.New("--supervisor-address takes the host name at which the Supervisor's API endpoint is reached, e.g. supervisor.example.com")
	}
	if o.supervisorCA != "" {
		text, _ := os.ReadFile(o.supervisorCA)
		cas := trust.Certificates(text)
		if len(cas) == 0 {
			return fmt.Errorf("--supervisor-ca %s is not a PEM certificate file", o.supervisorCA)
		}
		o.supervisorCAs = pemOf(cas)
	}
	if o.registry != "" && !registryName.MatchString(o.registry) {
		return errors.New("--registry must look like registry.example.com[:port][/path], in lower case")
	}
	if o.user == "" {
		var err error
		if o.user, err = con.AskFor("vSphere user (e.g. administrator@vsphere.local)", "pass --user USER"); err != nil {
			return err
		}
	}
	if o.user == "" || strings.ContainsFunc(o.user, func(r rune) bool { return r == ':' || unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return errors.New("unexpected characters in the user name")
	}
	return nil
}
