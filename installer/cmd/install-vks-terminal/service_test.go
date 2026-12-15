// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/b-team-hq/vks-terminal-vcenter/installer/internal/vsphere"
)

// A Supervisor Service file, as a release writes it.
const servicePackage = `apiVersion: data.packaging.carvel.dev/v1alpha1
kind: PackageMetadata
metadata:
  name: vks-terminal-vcenter.b-team-hq.github.io
spec:
  displayName: VKS Terminal
---
apiVersion: data.packaging.carvel.dev/v1alpha1
kind: Package
metadata:
  name: vks-terminal-vcenter.b-team-hq.github.io.v1.2.3
  version: not this one
spec:
  refName: vks-terminal-vcenter.b-team-hq.github.io
  version: "1.2.3"
  template:
    spec:
      fetch:
      - imgpkgBundle:
          image: ghcr.io/b-team-hq/vks-terminal-vcenter/bundle@sha256:1111
      template:
      - ytt:
          version: 0.0.0
  valuesSchema:
    openAPIv3:
      properties:
        requiredPrivilege:
          default: 'Namespaces.Manage'
        toolboxImage:
          default: "ghcr.io/b-team-hq/vks-terminal-vcfa/vks-terminal:1.36-0.12.0@sha256:2222"
        idleSignOutMinutes:
          default: 60
`

func TestPackageVersion(t *testing.T) {
	for name, c := range map[string]struct{ text, want string }{
		"a release's file":            {servicePackage, "1.2.3"},
		"without quotes":              {"kind: Package\nspec:\n  version: 1.2.3-rc.1\n", "1.2.3-rc.1"},
		"in single quotes":            {"kind: Package\nspec:\n  version: '1.2.3'\n", "1.2.3"},
		"the kind after the version":  {"spec:\n  version: 1.2.3\nkind: Package\n", "1.2.3"},
		"the first Package":           {"kind: Package\nspec:\n  version: 1.2.3\n---\nkind: Package\nspec:\n  version: 4.5.6\n", "1.2.3"},
		"after a document without":    {"kind: Package\nspec:\n  refName: a\n---\nkind: Package\nspec:\n  version: 4.5.6\n", "4.5.6"},
		"another kind":                {"kind: PackageMetadata\nspec:\n  version: 1.2.3\n", ""},
		"a version outside spec":      {"kind: Package\nmetadata:\n  version: 1.2.3\n", ""},
		"a version deeper in spec":    {"kind: Package\nspec:\n  template:\n    version: 1.2.3\n", ""},
		"a comment between":           {"kind: Package\nspec:\n# a comment\n  version: 1.2.3\n", "1.2.3"},
		"no version":                  {"kind: Package\nspec:\n  version:\n", ""},
		"nothing":                     {"", ""},
		"not a Supervisor Service":    {"<html>", ""},
		"a kind in another document":  {"spec:\n  version: 1.2.3\n---\nkind: Package\n", ""},
		"a document marker with more": {"--- # one\nkind: Package\nspec:\n  version: 1.2.3\n", "1.2.3"},
	} {
		if got := packageVersion([]byte(c.text)); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestImages(t *testing.T) {
	for image, want := range map[string][2]string{
		"ghcr.io/a/b@sha256:abc":                       {"ghcr.io/a/b", "sha256:abc"},
		"ghcr.io/a/b:1.36-0.12.0@sha256:abc":           {"ghcr.io/a/b", "sha256:abc"},
		"registry.example.com:5000/a/b@sha256:abc":     {"registry.example.com:5000/a/b", "sha256:abc"},
		"registry.example.com:5000/a/b:1.0@sha256:abc": {"registry.example.com:5000/a/b", "sha256:abc"},
		"registry.example.com:5000/b":                  {"registry.example.com:5000/b", "registry.example.com:5000/b"},
		"a/b:1.0":                                      {"a/b", "a/b:1.0"},
		"b":                                            {"b", "b"},
		"":                                             {"", ""},
	} {
		if got := [2]string{imageRepository(image), imageDigest(image)}; got != want {
			t.Errorf("%q: %q, want %q", image, got, want)
		}
	}
	for s, want := range map[string]string{`"a"`: "a", `'a'`: "a", `a`: "a", `"a`: `"a`, `"a'`: `"a'`, `""`: "", `"`: `"`, ``: "", `'"a"'`: `"a"`} {
		if got := unquote(s); got != want {
			t.Errorf("unquote(%q) = %q, want %q", s, got, want)
		}
	}
}

func TestPackageDefault(t *testing.T) {
	in := &installer{pkg: []byte(servicePackage)}
	for key, want := range map[string]string{
		"default":      "Namespaces.Manage", // the first in the file
		"refName":      "vks-terminal-vcenter.b-team-hq.github.io",
		"image":        "ghcr.io/b-team-hq/vks-terminal-vcenter/bundle@sha256:1111",
		"absent":       "",
		"ref.ame":      "",
		"valuesSchema": "",
	} {
		if got := in.packageDefault(key); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
}

func TestLoadPackage(t *testing.T) {
	folder := t.TempDir()
	write := func(text string) {
		if err := os.WriteFile(filepath.Join(folder, packageFile), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	load := func(registry string) (*installer, string, error) {
		con, said := quiet()
		in := &installer{o: &options{files: folder, registry: registry}, con: con}
		err := in.loadPackage(context.Background())
		return in, said.String(), err
	}
	write(servicePackage)
	in, said, err := load("")
	if err != nil || in.serviceVersion != "1.2.3" || string(in.pkg) != servicePackage || said != "" {
		t.Errorf("a release's file: version %q, error %v, said %q", in.serviceVersion, err, said)
	}
	// With a registry, its images are the same ones there: GitHub's registry and the owner go.
	in, said, err = load("registry.example.com:5000/mirror")
	moved := strings.NewReplacer("ghcr.io/b-team-hq/vks-terminal-vcenter/bundle@", "registry.example.com:5000/mirror/vks-terminal-vcenter/bundle@",
		"ghcr.io/b-team-hq/vks-terminal-vcfa/vks-terminal:", "registry.example.com:5000/mirror/vks-terminal-vcfa/vks-terminal:").Replace(servicePackage)
	if err != nil || string(in.pkg) != moved || said != "==> Images from registry.example.com:5000/mirror\n" {
		t.Errorf("with a registry: error %v, said %q, file:\n%s", err, said, in.pkg)
	}
	write(strings.ReplaceAll(servicePackage, "ghcr.io", "registry.example.org"))
	if _, _, err = load("registry.example.com"); err == nil || err.Error() != "supervisor-service.yaml names no image to pull from registry.example.com" {
		t.Errorf("a file with no image of GitHub's registry: error %v", err)
	}
	write(strings.ReplaceAll(servicePackage, `version: "1.2.3"`, "version: latest"))
	if _, _, err = load(""); err == nil || err.Error() != "supervisor-service.yaml is not a Supervisor Service file of VKS Terminal for vCenter" {
		t.Errorf("a file with no version: error %v", err)
	}
	os.Remove(filepath.Join(folder, packageFile))
	if _, _, err = load(""); err == nil || err.Error() != "cannot read "+filepath.Join(folder, packageFile) {
		t.Errorf("no file: error %v", err)
	}
	// Without --files, the file is this release's: an installer of no release has none.
	con, _ := quiet()
	in = &installer{o: &options{}, con: con}
	if err := in.loadPackage(context.Background()); err == nil || err.Error() != "which release? Use the install-vks-terminal of a GitHub release, or pass --files DIR" {
		t.Errorf("no release: error %v", err)
	}
}

func TestServiceConfig(t *testing.T) {
	in := &installer{
		o:       &options{vcenter: "vcenter.example.com"},
		sup:     vsphere.Supervisor{ID: "sup-1", Name: "one", Endpoint: "192.0.2.1"},
		trusted: "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n\n",
	}
	text := func() string {
		t.Helper()
		config, err := in.serviceConfig()
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := base64.StdEncoding.DecodeString(config)
		if err != nil {
			t.Fatal(err)
		}
		return string(decoded)
	}
	// As the installers have always sent it: vCenter keeps this text, and an upgrade reads it back.
	want := `{
  "vcenter": {
    "host": "vcenter.example.com",
    "address": "",
    "caBundle": "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
  },
  "supervisor": {
    "endpoint": "192.0.2.1"
  }
}
`
	if got := text(); got != want {
		t.Errorf("the least:\n%s\nwant:\n%s", got, want)
	}
	in.o.vcAddress, in.o.privilege, in.o.toolboxImage, in.o.idle = "192.0.2.3", "Demo.Use<&>", "registry.example.com/a/b@sha256:abc", "0"
	want = `{
  "vcenter": {
    "host": "vcenter.example.com",
    "address": "192.0.2.3",
    "caBundle": "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
  },
  "supervisor": {
    "endpoint": "192.0.2.1"
  },
  "requiredPrivilege": "Demo.Use<&>",
  "toolboxImage": "registry.example.com/a/b@sha256:abc",
  "idleSignOutMinutes": 0
}
`
	got := text()
	if got != want {
		t.Errorf("everything:\n%s\nwant:\n%s", got, want)
	}
	// And it reads back what it wrote.
	for key, want := range map[string]string{"vcenter.address": "192.0.2.3", "requiredPrivilege": "Demo.Use<&>", "toolboxImage": "registry.example.com/a/b@sha256:abc", "idleSignOutMinutes": "0"} {
		if value, ok := installedSetting([]byte(got), key); !ok || value != want {
			t.Errorf("%s reads back as %q, %v", key, value, ok)
		}
	}
}
