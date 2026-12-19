// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"strings"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/trust"
)

// --- Where the Supervisor is reached: at its endpoint as vCenter has it, or at a name -------------
//
// vCenter gives a Supervisor's API endpoint as an address, and its own CA signs the endpoint's
// certificate for that address. An organization that gives the endpoint a DNS name, and a
// certificate from its own CA or a public one, may have a certificate that names the name alone
// (a public CA signs none for a private address) and that vCenter's trusted roots do not verify.
// --supervisor-address and --supervisor-ca say so: this installer signs in to the Supervisor
// there, and the server signs its users in there (the service's supervisorAddress and
// supervisorCA settings). Those CAs verify the Supervisor's endpoint only: vCenter is verified as
// before.

// reach settles where this run reaches the Supervisor and what verifies it there besides
// vCenter's roots: this run's options, and for each one it does not give, what the installed
// service has, so that an upgrade, --register, --status and --remove find the Supervisor where
// the install did. --reset-settings takes this run's options alone. An install whose kept
// settings cannot be read ends here, with nothing changed; the other modes go on with what
// vCenter has.
func (in *installer) reach(ctx context.Context) error {
	if (in.o.supervisorAddress != "" && in.o.supervisorCAs != "") || in.o.resetSettings || in.vc == nil {
		return in.reached()
	}
	record, err := in.vc.API(ctx, http.MethodGet, in.servicePath(), nil)
	if err != nil {
		return err
	}
	if !record.OK() {
		return in.reached() // not installed here, or not readable: install says which
	}
	installed, none, known := settingsOf(record)
	if none || !known {
		return in.reached()
	}
	unread := func(key, option string) error {
		if in.o.mode != "install" {
			return nil
		}
		return fmt.Errorf("cannot read %s in the settings vCenter keeps for the installed service, so an upgrade could lose it. "+
			"Nothing changed. Pass %s to set it, or --reset-settings, with every option you need, to start from this version's defaults.", key, option)
	}
	if in.o.supervisorAddress == "" {
		switch v, ok := installedSetting(installed, "supervisorAddress"); {
		case !ok || (v != "" && !hostName.MatchString(v)):
			if err := unread("supervisorAddress", "--supervisor-address"); err != nil {
				return err
			}
		case v != "":
			in.o.supervisorAddress = v
			in.con.Note("keeping --supervisor-address %s from the last install: the Supervisor is reached there (--reset-settings drops it)", v)
		}
	}
	if in.o.supervisorCAs == "" {
		switch v, ok := installedSetting(installed, "supervisorCA"); {
		case !ok || (strings.TrimSpace(v) != "" && len(trust.Certificates([]byte(v))) == 0):
			if err := unread("supervisorCA", "--supervisor-ca"); err != nil {
				return err
			}
		case strings.TrimSpace(v) != "":
			in.o.supervisorCAs = pemOf(trust.Certificates([]byte(v)))
			in.con.Note("keeping the CAs of --supervisor-ca from the last install (--reset-settings drops them)")
		}
	}
	return in.reached()
}

// reached says where the Supervisor is reached, if not where vCenter has it.
func (in *installer) reached() error {
	if in.o.supervisorAddress != "" {
		in.con.Note("Reaching the Supervisor at %s (--supervisor-address), not at %s", in.o.supervisorAddress, in.sup.Endpoint)
	}
	if n := len(trust.Certificates([]byte(in.o.supervisorCAs))); n > 0 {
		in.con.Note("Its API endpoint is verified by vCenter's trusted roots and by %d CA certificate(s) of --supervisor-ca", n)
	}
	return nil
}

// supervisorAt is where the Supervisor's API endpoint is reached: --supervisor-address, or the
// address vCenter has.
func (in *installer) supervisorAt() string {
	if in.o.supervisorAddress != "" {
		return in.o.supervisorAddress
	}
	return in.sup.Endpoint
}

// supervisorRoots is what verifies the Supervisor's API endpoint: vCenter's trusted roots, and
// the CAs of --supervisor-ca.
func (in *installer) supervisorRoots() []*x509.Certificate {
	return append(trust.Certificates([]byte(in.trusted)), trust.Certificates([]byte(in.o.supervisorCAs))...)
}

// pemOf is certificates as PEM text.
func pemOf(certificates []*x509.Certificate) string {
	var text strings.Builder
	for _, c := range certificates {
		text.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}))
	}
	return text.String()
}
