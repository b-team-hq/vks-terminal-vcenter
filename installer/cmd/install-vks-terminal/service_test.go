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
  name: vks-terminal-vcenter.b-team-hq.github.io.1.2.3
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

// What a Supervisor Service file's documents say they are, and the version of the service in a
// file that is VKS Terminal for vCenter's: vCenter makes whatever service a file names.
func TestServiceFile(t *testing.T) {
	const (
		id       = "vks-terminal-vcenter.b-team-hq.github.io"
		metadata = "kind: PackageMetadata\nmetadata:\n  name: " + id + "\n"
		pkg      = "kind: Package\nmetadata:\n  name: " + id + ".1.2.3\nspec:\n  refName: " + id + "\n  version: 1.2.3\n"
	)
	not := func(why string) string { return why }
	for name, c := range map[string]struct{ text, version, why string }{
		"a release's file":              {servicePackage, "1.2.3", ""},
		"the least":                     {metadata + "---\n" + pkg, "1.2.3", ""},
		"the Package first":             {pkg + "---\n" + metadata, "1.2.3", ""},
		"in quotes":                     {metadata + "---\n" + strings.ReplaceAll(pkg, "version: 1.2.3", `version: "1.2.3"`), "1.2.3", ""},
		"in single quotes":              {metadata + "---\n" + strings.ReplaceAll(pkg, "version: 1.2.3", "version: '1.2.3'"), "1.2.3", ""},
		"a pre-release":                 {metadata + "---\n" + strings.ReplaceAll(pkg, "1.2.3", "1.2.3-rc.1"), "1.2.3-rc.1", ""},
		"the kind after the rest":       {metadata + "---\nmetadata:\n  name: " + id + ".1.2.3\nspec:\n  refName: " + id + "\n  version: 1.2.3\nkind: Package\n", "1.2.3", ""},
		"a comment between":             {metadata + "---\n" + strings.ReplaceAll(pkg, "spec:\n", "spec:\n# a comment\n"), "1.2.3", ""},
		"a document marker with more":   {"--- # one\n" + metadata + "--- # two\n" + pkg, "1.2.3", ""},
		"empty documents":               {"---\n" + metadata + "---\n---\n" + pkg + "---\n", "1.2.3", ""},
		"the add-on's file":             {strings.ReplaceAll(metadata+"---\n"+pkg, "vks-terminal-vcenter.", "vks-terminal."), "", not("its Package is of vks-terminal.b-team-hq.github.io, not of " + id)},
		"another product's metadata":    {strings.ReplaceAll(metadata, "vks-terminal-vcenter.", "vks-terminal.") + "---\n" + pkg, "", not("its PackageMetadata is of vks-terminal.b-team-hq.github.io, not of " + id)},
		"no PackageMetadata":            {pkg, "", not("it has no PackageMetadata, which names the service " + id)},
		"no Package":                    {metadata, "", not("it has no Package")},
		"two Packages":                  {metadata + "---\n" + pkg + "---\n" + strings.ReplaceAll(pkg, "1.2.3", "4.5.6"), "", not("it has more than one Package")},
		"two PackageMetadatas":          {metadata + "---\n" + metadata + "---\n" + pkg, "", not("it has more than one PackageMetadata")},
		"something else in it":          {metadata + "---\n" + pkg + "---\nkind: Secret\nmetadata:\n  name: x\n", "", not("it has a Secret, which a Supervisor Service file does not")},
		"a document without a kind":     {metadata + "---\n" + pkg + "---\nmetadata:\n  name: x\n", "", not("it has a document that names no kind")},
		"a name for another version":    {metadata + "---\n" + strings.ReplaceAll(pkg, "name: "+id+".1.2.3", "name: "+id+".1.2.4"), "", not("its Package is named " + id + ".1.2.4, not " + id + ".1.2.3")},
		"no name":                       {metadata + "---\nkind: Package\nspec:\n  refName: " + id + "\n  version: 1.2.3\n", "", not("its Package is named nothing, not " + id + ".1.2.3")},
		"no version":                    {metadata + "---\n" + strings.ReplaceAll(pkg, "version: 1.2.3", "version:"), "", not("its Package has no version (nothing)")},
		"a version that is none":        {metadata + "---\n" + strings.ReplaceAll(pkg, "version: 1.2.3", "version: latest"), "", not("its Package has no version (latest)")},
		"a version outside spec":        {metadata + "---\nkind: Package\nmetadata:\n  name: " + id + ".1.2.3\n  version: 1.2.3\nspec:\n  refName: " + id + "\n", "", not("its Package has no version (nothing)")},
		"a version deeper in spec":      {metadata + "---\nkind: Package\nmetadata:\n  name: " + id + ".1.2.3\nspec:\n  refName: " + id + "\n  template:\n    version: 1.2.3\n", "", not("its Package has no version (nothing)")},
		"a version in another document": {metadata + "---\nspec:\n  version: 1.2.3\n---\nkind: Package\nmetadata:\n  name: " + id + ".1.2.3\nspec:\n  refName: " + id + "\n", "", not("it has a document that names no kind")},
		"nothing":                       {"", "", not("it has no Package")},
		"not a Supervisor Service":      {"<html>", "", not("it has a document that names no kind")},
	} {
		version, err := serviceFile([]byte(c.text))
		if version != c.version || (err == nil) != (c.why == "") || (err != nil && err.Error() != c.why) {
			t.Errorf("%s: version %q and the error %v, want %q and %q", name, version, err, c.version, c.why)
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
	// The settings file as a release's Package carries it: the defaults that the Supervisor uses.
	in.pkg = []byte(packageSettings)
	for key, want := range map[string]string{
		"requiredPrivilege":  "Namespaces.Manage",
		"idleSignOutMinutes": "60",
		"toolboxImage":       "ghcr.io/b-team-hq/vks-terminal/vks-terminal@sha256:" + strings.Repeat("2", 64),
		"namespace":          "",
		"vcenter":            "",
		"host":               "",
	} {
		if got := in.packageDefault(key); got != want {
			t.Errorf("%s in a release's settings file: %q, want %q", key, got, want)
		}
	}
	// What is after the value is not part of it, and what is not a value is none.
	for line, want := range map[string]string{
		"key: value":              "value",
		"    key:   value  ":      "value",
		"key: value\r":            "value",
		"key: value #! why":       "value",
		"key: 60 # minutes":       "60",
		`key: "a #b"`:             "a #b",
		"key: 'a'":                "a",
		"key: #@ data.values.key": "",
		"key: # nothing":          "",
		"key:":                    "",
		"other: value":            "",
	} {
		in.pkg = []byte("first: line\n" + line + "\nkey: later\n")
		if strings.HasPrefix(line, "other") {
			in.pkg = []byte(line + "\n")
		}
		if got := in.packageDefault("key"); got != want {
			t.Errorf("%q: %q, want %q", line, got, want)
		}
	}
}

// packageSettings is the settings file of a release's Supervisor Service file, as the Package
// carries it: inline, as it is in the repository, with the defaults that the Supervisor uses.
const packageSettings = `      fetch:
        - inline:
            paths:
              config/values.yaml: |
                #@data/values-schema
                ---
                #@schema/validation min_len=1
                namespace: ""
                vcenter:
                  #@schema/desc "vCenter's name, as its certificate gives it"
                  host: ""
                #@schema/desc "The vCenter privilege, on the root folder, that users need to open a terminal"
                requiredPrivilege: Namespaces.Manage
                #@schema/validation min=0, max=600
                idleSignOutMinutes: 60
                #@schema/desc "The image of the users' toolbox pods: a VKS Terminal toolbox image, by digest"
                toolboxImage: ghcr.io/b-team-hq/vks-terminal/vks-terminal@sha256:2222222222222222222222222222222222222222222222222222222222222222
`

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
	if _, _, err = load(""); err == nil || err.Error() != "supervisor-service.yaml is not a Supervisor Service file of VKS Terminal for vCenter: its Package has no version (latest)" {
		t.Errorf("a file with no version: error %v", err)
	}
	// Another product's file is refused before vCenter is given it: vCenter would make its service.
	write(strings.ReplaceAll(servicePackage, "vks-terminal-vcenter.b-team-hq", "vks-terminal.b-team-hq"))
	if in, _, err = load(""); err == nil || in.serviceVersion != "" || err.Error() != "supervisor-service.yaml is not a Supervisor Service file of VKS Terminal for vCenter: "+
		"its Package is of vks-terminal.b-team-hq.github.io, not of vks-terminal-vcenter.b-team-hq.github.io" {
		t.Errorf("the add-on's file: version %q, error %v", in.serviceVersion, err)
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
	in.o.directAddress = "terminal.example.com:8443"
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
  "idleSignOutMinutes": 0,
  "directAddress": "terminal.example.com:8443"
}
`
	got := text()
	if got != want {
		t.Errorf("everything:\n%s\nwant:\n%s", got, want)
	}
	// And it reads back what it wrote.
	for key, want := range map[string]string{"vcenter.address": "192.0.2.3", "requiredPrivilege": "Demo.Use<&>", "toolboxImage": "registry.example.com/a/b@sha256:abc", "idleSignOutMinutes": "0",
		"directAddress": "terminal.example.com:8443"} {
		if value, ok := installedSetting([]byte(got), key); !ok || value != want {
			t.Errorf("%s reads back as %q, %v", key, value, ok)
		}
	}
}
