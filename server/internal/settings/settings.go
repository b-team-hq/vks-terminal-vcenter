// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package settings reads the server's settings: settings.json, which the Supervisor Service writes
// into a ConfigMap from the values the administrator gave when installing it.
package settings

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

// Settings are what the server needs to know about the VCF it runs in. None of it is secret.
type Settings struct {
	// Namespace is the service's own vSphere Namespace, where the toolbox pods run. The
	// POD_NAMESPACE environment variable, when set, wins.
	Namespace string `json:"namespace"`
	VCenter   struct {
		// Host is vCenter's name as its certificate gives it, such as vcenter.example.com.
		Host string `json:"host"`
		// Address, if set, is dialled instead of resolving Host.
		Address string `json:"address"`
		// CABundle is vCenter's trusted root certificates (PEM). They must verify vCenter, and the
		// Supervisor's API endpoint unless SupervisorCA does.
		CABundle string `json:"caBundle"`
	} `json:"vcenter"`
	Supervisor struct {
		// Endpoint is the Supervisor's API address (host or host:port), as kubectl vsphere login
		// uses it: its /wcp/login signs users in.
		Endpoint string `json:"endpoint"`
	} `json:"supervisor"`
	// SupervisorAddress is the name at which the server reaches the Supervisor's API endpoint,
	// where that is not Supervisor.Endpoint: an organization gives the endpoint a DNS name and a
	// certificate for that name, and a certificate from a public CA names no private address.
	// Users are signed in to the Supervisor there. Empty (the default) is Supervisor.Endpoint.
	SupervisorAddress string `json:"supervisorAddress"`
	// SupervisorCA is CA certificates (PEM) that verify the Supervisor's API endpoint besides
	// vCenter's (VCenter.CABundle), for an endpoint whose certificate comes from a CA that
	// vCenter does not list. They verify nothing else, and not vCenter: the server's only call
	// that they cover is the one that signs a user in to the Supervisor. Empty (the default)
	// adds none.
	SupervisorCA string `json:"supervisorCA"`
	// RequiredPrivilege is the vCenter privilege a user needs on the root folder to use the
	// terminal, such as Namespaces.Manage.
	RequiredPrivilege string `json:"requiredPrivilege"`
	// ToolboxImage is the image of the users' toolbox pods: a VKS Terminal toolbox image.
	ToolboxImage string `json:"toolboxImage"`
	// IdleSignOutMinutes signs out a user who has neither opened a terminal nor typed in one for
	// this many minutes, removing their tokens from their toolbox pod. Unset means 60; 0 never
	// signs anyone out for being idle.
	IdleSignOutMinutes *int `json:"idleSignOutMinutes"`

	roots, supervisorRoots *x509.CertPool
}

// Load reads and checks the settings file at path.
func Load(path string) (*Settings, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the settings: %w", err)
	}
	s, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("settings %s: %w", path, err)
	}
	if ns := os.Getenv("POD_NAMESPACE"); ns != "" {
		s.Namespace = ns
	}
	if s.Namespace == "" {
		return nil, errors.New("no namespace: set POD_NAMESPACE or namespace in the settings")
	}
	return s, nil
}

var (
	// digestRef is an image reference pinned by digest.
	digestRef = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)
	// hostPort is a host name or an address, with a port or without.
	hostPort = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?(:[0-9]{1,5})?$`)
)

// Parse reads settings from JSON and checks them.
func Parse(b []byte) (*Settings, error) {
	var s Settings
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	var missing []string
	for name, v := range map[string]string{
		"vcenter.host":        s.VCenter.Host,
		"vcenter.caBundle":    s.VCenter.CABundle,
		"supervisor.endpoint": s.Supervisor.Endpoint,
		"toolboxImage":        s.ToolboxImage,
	} {
		if strings.TrimSpace(v) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing %s", strings.Join(sorted(missing), ", "))
	}
	if m := s.IdleSignOutMinutes; m != nil && (*m < 0 || *m > 600) {
		return nil, fmt.Errorf("idleSignOutMinutes: %d is not between 0 and 600", *m)
	}
	// Every user's tokens go into pods of this image, so it must be pinned: a moved tag must not
	// change what receives them.
	if !digestRef.MatchString(s.ToolboxImage) {
		return nil, fmt.Errorf("toolboxImage %s is not pinned by digest (<repository>@sha256:<digest>)", s.ToolboxImage)
	}
	if s.RequiredPrivilege == "" {
		s.RequiredPrivilege = "Namespaces.Manage"
	}
	if s.SupervisorAddress != "" && !hostPort.MatchString(s.SupervisorAddress) {
		return nil, fmt.Errorf("supervisorAddress %q is not a host name or an address, with a port or without", s.SupervisorAddress)
	}
	s.roots, s.supervisorRoots = x509.NewCertPool(), x509.NewCertPool()
	for _, pool := range []*x509.CertPool{s.roots, s.supervisorRoots} {
		if err := addCertificates(pool, "vcenter.caBundle", s.VCenter.CABundle); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(s.SupervisorCA) != "" {
		if err := addCertificates(s.supervisorRoots, "supervisorCA", s.SupervisorCA); err != nil {
			return nil, err
		}
	}
	return &s, nil
}

// addCertificates adds the certificates in bundle (PEM) to roots. A bundle that holds none, or
// one that cannot be read, is an error that names the setting.
func addCertificates(roots *x509.CertPool, setting, bundle string) error {
	n, rest := 0, []byte(bundle)
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
		roots.AddCert(c)
		n++
	}
	if n == 0 {
		return fmt.Errorf("%s holds no PEM certificate", setting)
	}
	return nil
}

// SupervisorAt is where the server reaches the Supervisor's API endpoint, to sign users in:
// SupervisorAddress, or the endpoint as vCenter has it.
func (s *Settings) SupervisorAt() string {
	if s.SupervisorAddress != "" {
		return s.SupervisorAddress
	}
	return s.Supervisor.Endpoint
}

// IdleSignOut is how long a user may be idle before being signed out (see IdleSignOutMinutes);
// zero never signs anyone out.
func (s *Settings) IdleSignOut() time.Duration {
	if s.IdleSignOutMinutes == nil {
		return DefaultIdleSignOut
	}
	return time.Duration(*s.IdleSignOutMinutes) * time.Minute
}

// DefaultIdleSignOut is IdleSignOut when the settings do not say.
const DefaultIdleSignOut = time.Hour

// Roots are the certificates that verify vCenter: its trusted roots.
func (s *Settings) Roots() *x509.CertPool { return s.roots }

// SupervisorRoots are the certificates that verify the Supervisor's API endpoint: vCenter's
// trusted roots, and those of SupervisorCA.
func (s *Settings) SupervisorRoots() *x509.CertPool { return s.supervisorRoots }

func sorted(a []string) []string {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
	return a
}
