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
- The Supervisor must reach vCenter by the name its certificate gives, and pull from `ghcr.io`, or
  from a registry the images are mirrored to.
- A vCenter administrator to install it, from macOS or Linux. To open a terminal, a user needs the
  **Namespaces.Manage** privilege on vCenter's root folder, and their password, typed once in the
  page.

## Install

From a [GitHub release](https://github.com/b-team-hq/vks-terminal-vcenter/releases), download
`install-vks-terminal`, `supervisor-service.yaml` and `SHA256SUMS`, check them, and run the installer
as a vCenter administrator:

```bash
sha256sum -c SHA256SUMS        # shasum -a 256 -c SHA256SUMS on macOS
bash install-vks-terminal install --vcenter vcenter.example.com --package supervisor-service.yaml
```

Then reload the vSphere Client: **VKS Terminal** is in the main menu. The
[Supervisor Service's README](supervisor-service/README.md) has the installer's options, and how
to upgrade and uninstall.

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

## Components

Each folder is one component. Those that build have a `README.md` and a `Makefile` that checks
and builds them.

| Folder | What it is | Built with |
| --- | --- | --- |
| [server](server/README.md) | The Go server: the page's API, who the user is, their tokens and toolbox pods, the terminal; and its image | podman (Go in a pinned container) |
| [plugin](plugin/README.md) | The vSphere Client page: a terminal, with xterm.js | npm, esbuild |
| [supervisor-service](supervisor-service/README.md) | The Supervisor Service that runs the server: its Kubernetes objects, its definition for vCenter, and `install-vks-terminal`, which installs it and registers the plugin | ytt; bash for the installer |
| [docs](docs) | The [architecture](docs/architecture.md) and the [security model](docs/security.md) | |

To build and run your own: `make -C server image` (it builds the page too), push the image to a
registry the Supervisor pulls from, build the Supervisor Service file for its digest with
`make -C supervisor-service release IMAGE=<repository>@sha256:<digest>`, and install that file.

## Versions and releases

[VERSION](VERSION) is the version of every component. A release is one tag, `v<version>`, on a
commit in `main`: GitHub Actions checks every component, publishes the image to
`ghcr.io/b-team-hq/vks-terminal-vcenter/vks-terminal-vcenter:<version>`, builds the Supervisor
Service file for it by digest, and makes the GitHub release with that file, the install script and
`SHA256SUMS`. A version is released once.
