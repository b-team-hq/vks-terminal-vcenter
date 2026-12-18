# VKS Terminal for vCenter

A terminal for the Supervisor, its vSphere Namespaces and their VKS clusters, inside the vSphere
Client. A vSphere administrator opens **VKS Terminal** in vCenter, signs in once, and gets a shell
with kubectl, k9s, helm and the other CLIs of
[VKS Terminal](https://github.com/b-team-hq/vks-terminal-vcfa)'s toolbox images, acting as that
administrator. It is the vCenter counterpart of VKS Terminal, which does the same for tenants in
the VCF Automation portal.

![Opening VKS Terminal in the vSphere Client, signing in to the Supervisor, running kubectl and k9s, then signing out](docs/images/demo.gif)

© Broadcom, under the Apache License 2.0 ([LICENSE](LICENSE), [NOTICE](NOTICE)). It is not a
supported Broadcom product: it signs users in through Supervisor APIs that are not documented for
other clients, which a later vCenter release may change
([details](docs/architecture.md#interfaces-it-depends-on)).

> **main and the releases differ.** This README describes `main`, which may be ahead of the latest
> release. The quickstart commands download the latest *release*: for its instructions, read the
> README at that release's tag ([releases](https://github.com/b-team-hq/vks-terminal-vcenter/releases)).

## Quickstart

Needs vCenter 9 with a Supervisor that gives out load balancer addresses and pulls from `ghcr.io`
(tested on VCF 9.1.2), and [what is listed below](#what-it-needs).

1. A vCenter administrator installs it, from macOS or Linux:

   ```bash
   curl -fsSLo install-vks-terminal "https://github.com/b-team-hq/vks-terminal-vcenter/releases/latest/download/install-vks-terminal_$(uname -s)_$(uname -m)"
   chmod +x install-vks-terminal
   ./install-vks-terminal
   ```

   or from Windows, in PowerShell:

   ```powershell
   curl.exe -fsSLo install-vks-terminal.exe https://github.com/b-team-hq/vks-terminal-vcenter/releases/latest/download/install-vks-terminal_Windows_x86_64.exe
   .\install-vks-terminal.exe
   ```

2. Users reload the vSphere Client and [open a terminal](#open-a-terminal).

The installer asks for what it needs, and asks before it changes anything.

## What it needs

- vCenter 9 with a Supervisor whose workload network gives out load balancer addresses (tested on
  VCF 9.1.2). vCenter must reach the service's load balancer address on port 443: the vSphere
  Client reaches the page through vCenter.
- The Supervisor must reach vCenter by the name its certificate gives, and pull from `ghcr.io`, or
  from a registry the images are mirrored to.
- A vCenter administrator to install it: from macOS 13 or later, Linux, or Windows 10 or Windows
  Server 2019 or later. The installer is one file, with nothing to install first: one for x86-64
  and one for Arm on macOS and on Linux, and one for x86-64 on Windows. The machine must reach
  vCenter, the Supervisor's API endpoint, the service's load balancer address on port 443, and
  GitHub. To open a terminal, a user needs the **Namespaces.Manage** privilege on vCenter's root
  folder, and their password, typed once in the page.

## What the installer does

`install-vks-terminal` (its source is in [installer](installer/README.md)) asks for vCenter's
address, a vSphere user and their password, and the Supervisor if vCenter has more than one. VKS
Terminal for vCenter runs on
one Supervisor per vCenter: its plugin is one per vCenter, so the installer refuses a second
Supervisor ([why, and what could change that](docs/architecture.md#more-than-one-supervisor)). If this machine does not trust
vCenter's certificate, it finds the root CA in vCenter's own CA list and shows its fingerprint to
check before trusting it. Then, once you say yes, it:

1. downloads its release's `supervisor-service.yaml`, checked against the release's `SHA256SUMS`,
   and adds the Supervisor Service *VKS Terminal for vCenter* (or that new version) to vCenter;
2. installs it on the Supervisor, or upgrades it, with vCenter's name, its trusted root
   certificates and the Supervisor's API endpoint as the service's settings. It is not signed by
   Broadcom, so vCenter installs it as an unverified service;
3. waits until the Supervisor runs the server with these settings, finds its load balancer address
   and the certificate it generated, and registers the vSphere Client plugin with that certificate
   pinned;
4. reads everything `--status` shows and checks it against what an install makes. If something is
   missing, or cannot be checked, it says what and exits 1, with the service installed
   ([what it checks](docs/architecture.md#what-the-installer-makes-and-removes)).

**VKS Terminal** is then in the vSphere Client's main menu and under Shortcuts > Plugins. To
upgrade, run the new release's installer. vCenter upgrades a service only to a newer version: the
installer holds the two versions against each other first, and stops before it changes anything if
the installed one is newer. To go back, remove it first.

An upgrade keeps the settings given at the last install or upgrade that it is not given again:
`--vcenter-address`, `--privilege`, `--idle-sign-out`, `--direct-address`, and a `--toolbox-image`
from another repository than the release's (a private one, say). It says which it keeps. A toolbox image from
the release's own repository may be the last release's default, so the installer asks whether to
move it to the new release's (with `--yes`, it does). Pass an option again to change it, or
`--reset-settings` to start from the new release's defaults. If it cannot read a setting vCenter
keeps for the installed service, it stops before it changes anything and says which option to pass.

Options go after its name, for example `./install-vks-terminal --status`, and are the same on
every system; `--help` lists them.

| Option | When |
| --- | --- |
| `--status` | Show everything VKS Terminal has: the service on each Supervisor, the service and its versions in vCenter, the plugin's registration, and every object in the service's vSphere Namespace, VKS Terminal's and not ([what it checks](docs/architecture.md#what-the-installer-makes-and-removes)) |
| `--register` | Register the plugin again, for example after the service's address changed |
| `--remove` | Unregister the plugin, delete every user's toolbox pod, uninstall the service, wait until the Supervisor has deleted the service's vSphere Namespace (a minute or more), then delete the service from vCenter, unless `--keep-service`. **It stops every user's running toolbox work and permanently deletes the files in their toolboxes, and the Supervisor may delete the whole vSphere Namespace with anything else that is in it:** its question says so, with how many toolbox pods there are, before anything is deleted. It says "Removed" only once nothing is left; otherwise it lists what is, and why, and exits 1: run it again once the cause is fixed. Where a Supervisor keeps the vSphere Namespace, it deletes what is shown to be VKS Terminal's in it, each object by its UID, and leaves the rest: an object that only has its label, or a name like its own, is listed apart and left ([what it deletes](docs/architecture.md#what-the-installer-makes-and-removes)). An install straight after waits until vCenter has finished deleting the vSphere Namespace, ten minutes at most |
| `--vcenter HOST`, `--user USER`, `--supervisor NAME` | Instead of the questions. `--supervisor` takes the Supervisor's name or its ID; two Supervisors of one name are told apart by their IDs. The password comes from `VSPHERE_PASSWORD`, if set, and the user from `VSPHERE_USER` |
| `--ca FILE` | The CA that signs vCenter's certificate, instead of finding and asking |
| `--resolve HOST:443:IP` | This machine cannot resolve vCenter's name: the address to connect to for it |
| `--files DIR` | Install the `supervisor-service.yaml` in DIR instead of downloading it, for example one you built. It must be this service's file: its one Package and PackageMetadata, named for the service and its version. Any other file is refused before vCenter is given it |
| `--vcenter-address ADDR` | The Supervisor cannot resolve vCenter's name: an address to reach it at |
| `--privilege PRIVILEGE` | Users need another vCenter privilege than `Namespaces.Manage` |
| `--toolbox-image IMAGE` | The users' toolbox pods should run another [VKS Terminal](https://github.com/b-team-hq/vks-terminal-vcfa) toolbox image, pinned by digest |
| `--idle-sign-out MINUTES` | Sign users out after another idle time than 60 minutes; `0` never does |
| `--direct-address ADDR` | Also open the terminal to the users of vSphere Namespaces, who have no privilege in vCenter: they open `https://ADDR/` and sign in to the Supervisor there. Off unless given ([what it adds](#for-the-users-of-vsphere-namespaces)) |
| `--yes` | Answer yes to every question, except whether to trust a CA |
| `--version`, `--licenses` | The installer's version, which is the release it installs; the licences of what is in it |

The installer is not signed with an Apple or a Microsoft certificate. Downloaded with `curl`, as
above, it runs. A browser marks what it downloads, and macOS and Windows may then refuse to run
it: download it with `curl` instead. Windows with Smart App Control on is reported to refuse a
program that is not signed however it arrived: there, run the Linux one in WSL. To check that a
file is the one this repository's release workflow built, see
[the security notes](docs/security.md#building-and-releasing).

What it does with the password, and how it verifies every connection, is in
[the security notes](docs/security.md#the-installer).

## Open a terminal

1. In the vSphere Client, open **VKS Terminal**.
2. Type your password and click **Sign in**. The page signs you in to the Supervisor once, and your
   sign-in lasts about ten hours, or until you go an hour without opening a terminal or typing in
   one.
3. The first time, the page creates your toolbox pod, which takes a few seconds once its image is
   on the Supervisor.

kubectl's contexts are `supervisor`, one per vSphere Namespace, and `<vSphere Namespace>/<cluster>`
for each VKS cluster; the current one is `supervisor`, or the cluster when there is only one. Check
that you are yourself:

```bash
kubectl auth whoami
```

Leaving the page keeps your shell running in its pod: open the page again to return to it.
**Sign out and delete toolbox** ends your session in both places it lives. The server keeps your
sign-in and could hand fresh tokens to any new toolbox, so it forgets you: nobody at this browser can
get a toolbox with your access again without your password. Your pod holds the tokens kubectl uses,
so it is deleted, with its files, its shell and any program still running in it. Signing out after
an idle hour or when your sign-in expires does the same, so a long job you leave running ends then.
Every sign-out also clears the page's terminal, scrollback included, so the next person at the
browser cannot scroll back through your session.
Resizing the page reconnects to the same shell, which redraws.
What you type while the terminal reconnects is not sent: the status line says so until it is back.

To put files from your computer into the toolbox, click **Upload files**, or drop files on the
terminal, then choose a folder in your home folder (or leave it empty for the home folder itself)
and click **Upload**. Files only, not folders; a file of the same name is replaced only after you
click **Replace**. The home folder holds 2 GiB: an upload that does not fit is refused before
anything is sent. Uploaded files are deleted with the pod when you sign out; to keep work, push it
with git. There is no download yet. Uploads need a toolbox image with `vks-terminal-files`
([VKS Terminal](https://github.com/b-team-hq/vks-terminal-vcfa) 0.13.0 or later); an earlier one
says so.

### For the users of vSphere Namespaces

A user who has only a role in a vSphere Namespace (View is enough) has no privilege in vCenter, and
so no VKS Terminal in the vSphere Client. Installed with `--direct-address ADDR`, the service also
serves them, without anything installed in a VKS cluster and without any right added to any user:

1. In the Local Consumption Interface, in their vSphere Namespace, they open the Deployment
   **open-vks-terminal** and its YAML. Its annotation
   `vks-terminal-vcenter.b-team-hq.github.io/open` holds the terminal's address, which the YAML view
   shows as a link (Ctrl+click, or Cmd+click, opens it). The service keeps that Deployment, with no
   replicas, in every vSphere Namespace, and only the service can create or change a Deployment of
   that name.
2. At that address they sign in with the user name and password they use for the Local Consumption
   Interface and `kubectl vsphere login`.
3. The terminal is theirs as above: kubectl acts as them, on the vSphere Namespaces and VKS
   clusters they have, and on nothing else.

Who may sign in there: any user who can list the clusters of at least one vSphere Namespace of the
Supervisor. The server checks that again every minute, and a user who has lost a vSphere Namespace
they had is signed out, which deletes their toolbox pod.

`ADDR` is the name or address at which those users reach the server: the external address of the
Service `vks-terminal-vcenter` in the service's vSphere Namespace, or a DNS name for it. The server's
certificate is its own, self-signed, so their browsers warn about it until you give the server a
certificate they trust: **this is a preview**, and [the security notes](docs/security.md#direct-sign-in)
list what it does not do yet.

## Components

Each folder is one component. Those that build have a `README.md` and a `Makefile` that checks
and builds them.

| Folder | What it is | Built with |
| --- | --- | --- |
| [server](server/README.md) | The Go server: the page's API, who the user is, their tokens and toolbox pods, the terminal; and its image | podman (Go in a pinned container) |
| [plugin](plugin/README.md) | The vSphere Client page: a terminal, with xterm.js | npm, esbuild |
| [supervisor-service](supervisor-service/README.md) | The Supervisor Service that runs the server: its Kubernetes objects and its definition for vCenter | ytt |
| [installer](installer/README.md) | [`install-vks-terminal`](#what-the-installer-does), in Go: one file for each system. `make -C installer check build test-build` runs its unit tests, builds it and checks this machine's build; a whole install needs a lab | podman (Go in a pinned container) |
| [docs](docs) | The [architecture](docs/architecture.md), the [security model](docs/security.md), and [installing from a private registry](docs/air-gap.md) | |


To build and run your own: `make -C server image` (it builds the page too), push the image to a
registry the Supervisor pulls from, build the Supervisor Service file for its digest with
`make -C supervisor-service release IMAGE=<repository>@sha256:<digest>`, and install that file
with `install-vks-terminal --files supervisor-service/dist` (a release's installer, or yours:
`make -C installer build`).

## Versions and releases

[VERSION](VERSION) is the version of every component. A release is one tag, `v<version>`, on a
commit in `main`: GitHub Actions checks every component, publishes the image to
`ghcr.io/b-team-hq/vks-terminal-vcenter/vks-terminal-vcenter:<version>`, builds the Supervisor
Service file for it by digest, and makes the GitHub release with that file, the installer for each
system (each of that version, so that it downloads that file) and `SHA256SUMS`. It also pushes
those files as an imgpkg bundle, `ghcr.io/b-team-hq/vks-terminal-vcenter/release:<version>`, which
lists both images by digest, for [a private registry](docs/air-gap.md). A version is released once.
