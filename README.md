# VKS Terminal for vCenter

A terminal for the Supervisor, its vSphere Namespaces and their VKS clusters, inside the vSphere
Client. A vSphere administrator opens **VKS Terminal** in vCenter, signs in once, and gets a shell
with kubectl, k9s, helm and the other CLIs of
[VKS Terminal](https://github.com/b-team-hq/vks-terminal)'s toolbox images, acting as that
administrator. It is the vCenter counterpart of VKS Terminal, which does the same for tenants in
the VCF Automation portal.

© Broadcom, under the Apache License 2.0 ([LICENSE](LICENSE), [NOTICE](NOTICE)). It is not a
supported Broadcom product: it signs users in through Supervisor APIs that are not documented for
other clients, which a later vCenter release may change
([details](docs/architecture.md#interfaces-it-depends-on)).

## What it needs

- vCenter 9 with a Supervisor whose workload network gives out load balancer addresses (tested on
  VCF 9.1.2). vCenter must reach the service's load balancer address on port 443: the vSphere
  Client reaches the page through vCenter.
- The Supervisor must reach vCenter by the name its certificate gives (or by `--vcenter-address`),
  and pull from `ghcr.io`, or from a registry the images are mirrored to.
- A machine to install from: macOS or Linux, with bash, curl, jq and openssl, reaching vCenter and
  the Supervisor's API endpoint.
- A vCenter administrator to install it. To open a terminal, a user needs the
  **Namespaces.Manage** privilege on vCenter's root folder (`--privilege` changes it), and their
  password, typed once in the page.

## Install

From a [GitHub release](https://github.com/b-team-hq/vks-terminal-vcenter/releases), download
`vks-terminal-vcenter.sh`, `vks-terminal-vcenter-<version>.yml` and `SHA256SUMS`, check them, and
run the script as a vCenter administrator:

```bash
sha256sum -c SHA256SUMS        # shasum -a 256 -c SHA256SUMS on macOS
chmod +x vks-terminal-vcenter.sh
./vks-terminal-vcenter.sh install --vcenter vcenter.example.com --package vks-terminal-vcenter-<version>.yml
```

The script asks for the password of `VCENTER_USER` (default `administrator@vsphere.local`), then:

1. adds the Supervisor Service *VKS Terminal for vCenter* (or the new version) to vCenter;
2. installs it on the Supervisor, or upgrades it, with vCenter's name, its trusted root
   certificates and the Supervisor's API endpoint as the service's settings. VKS Terminal for
   vCenter is not signed by Broadcom, so vCenter installs it as an unverified service;
3. waits for the server, finds its load balancer address and the certificate it generated, and
   registers the vSphere Client plugin with that certificate pinned.

Reload the vSphere Client: **VKS Terminal** is in the main menu and under Shortcuts > Plugins.

Options: `--supervisor` when vCenter has several Supervisors, `--cacert` when the system does not
trust vCenter's certificate, `--vcenter-address` when the Supervisor cannot resolve vCenter's
name, `--privilege` and `--toolbox-image` (see [settings](docs/architecture.md#settings)).
`status` shows what is installed; `register` registers the plugin again, for example after the
service's address changed; `uninstall` removes the plugin, the toolbox pods, the service and the
server's certificate (`--keep-service` keeps the service's versions in vCenter). The Supervisor
keeps the service's empty vSphere Namespace.

To upgrade, run `install` with the new version's file.

## Open a terminal

1. In the vSphere Client, open **VKS Terminal**.
2. Type your password and click **Sign in**. The page signs you in to the Supervisor once, and your
   sign-in lasts about ten hours.
3. The first time, the page creates your toolbox pod, which takes a few seconds once its image is
   on the Supervisor.

kubectl's contexts are `supervisor`, one per vSphere Namespace, and `<vSphere Namespace>/<cluster>`
for each VKS cluster; the current one is `supervisor`, or the cluster when there is only one. Check
that you are yourself:

```bash
kubectl auth whoami
```

Leaving the page keeps your shell running in its pod: open the page again to return to it.
**Sign out** forgets your tokens on the server; **Delete toolbox** deletes your pod, its files and
its shell. Resizing the page reconnects to the same shell, which redraws.

## How it works

The [architecture](docs/architecture.md) describes the parts, what crosses each connection, and
what is kept where: in short, your password goes to the Supervisor once and is never stored, and
your tokens live only in the server's memory and in a memory-backed volume of your own pod.

## Build it

```bash
make check          # Go (gofmt, vet, tests: in a container, offline), the page, shellcheck
make image          # vks-terminal-vcenter:<VERSION>, with podman
make package IMAGE_REF=<registry>/<repository>@sha256:<digest>   # dist/vks-terminal-vcenter-<VERSION>.yml
```

Go runs in a container pinned by digest; the page needs Node.js 22.14 or later. `package/test DIR`
renders the package with ytt as the Supervisor would.

To run a build of your own, push the image to a registry the Supervisor pulls from, then build the
Supervisor Service file for its digest with `make package` and install that file.

## Versions and releases

[VERSION](VERSION) is the version of every part. A release is one tag, `v<version>`, on a commit in
`main`: GitHub Actions checks every part, publishes the image to
`ghcr.io/b-team-hq/vks-terminal-vcenter/vks-terminal-vcenter:<version>`, builds the Supervisor
Service file for it by digest, and makes the GitHub release with that file, the install script and
`SHA256SUMS`. A version is released once.
