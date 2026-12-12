# Installer

`install-vks-terminal` installs VKS Terminal for vCenter on a Supervisor and registers its vSphere
Client plugin, shows what is installed, or removes it. A vCenter administrator runs it from macOS
or Linux, with bash, curl, jq and openssl, on a machine that reaches vCenter and the Supervisor's
API endpoint.

## Install or upgrade

From a [GitHub release](https://github.com/b-team-hq/vks-terminal-vcenter/releases), download
`install-vks-terminal`, `supervisor-service.yaml` and `SHA256SUMS`, then:

```bash
sha256sum -c SHA256SUMS        # shasum -a 256 -c SHA256SUMS on macOS
bash install-vks-terminal install --vcenter vcenter.example.com --package supervisor-service.yaml
```

It asks for the password of `VCENTER_USER` (default `administrator@vsphere.local`), then:

1. adds the Supervisor Service *VKS Terminal for vCenter* (or its new version) to vCenter;
2. installs it on the Supervisor, or upgrades it, with vCenter's name, its trusted root
   certificates and the Supervisor's API endpoint as the service's settings. It is not signed by
   Broadcom, so vCenter installs it as an unverified service;
3. waits for the server, finds its load balancer address and the certificate it generated, and
   registers the vSphere Client plugin with that certificate pinned.

Reload the vSphere Client: **VKS Terminal** is in the main menu and under Shortcuts > Plugins. To
upgrade, run `install` with the new version's `supervisor-service.yaml`. vCenter upgrades a service
only to a newer version: to go back, uninstall first.

## Commands

| Command | What it does |
| --- | --- |
| `install` | Adds the service (`--package FILE`), installs or upgrades it, and registers the plugin |
| `register` | Registers the plugin again, for example after the service's address changed |
| `status` | Shows the service, its address and the plugin's registration |
| `uninstall` | Unregisters the plugin, deletes the toolbox pods, uninstalls the service and deletes the server's certificate; then deletes the service from vCenter, unless `--keep-service`. The Supervisor keeps the service's empty vSphere Namespace |

## Options

| Option | When |
| --- | --- |
| `--vcenter HOST` | Always: vCenter's name, as its certificate gives it |
| `--package FILE` | With `install`: the release's `supervisor-service.yaml` |
| `--supervisor NAME\|ID` | vCenter has more than one Supervisor |
| `--cacert FILE` | This machine does not trust vCenter's certificate: the CA certificates that do |
| `--vcenter-address ADDR` | The Supervisor cannot resolve vCenter's name: an address to reach it at |
| `--privilege PRIVILEGE` | Users need another vCenter privilege than `Namespaces.Manage` |
| `--toolbox-image IMAGE` | The users' toolbox pods should run another [VKS Terminal](https://github.com/b-team-hq/vks-terminal) toolbox image |
| `--keep-service` | With `uninstall`: keep the service and its versions in vCenter |

The environment gives the user, `VCENTER_USER`, and the password, `VCENTER_PASSWORD`; without it,
the script asks for the password on the terminal.

## What it is careful about

- The password goes to curl through a file descriptor or a pipe: never on a command line, in a
  file or in the environment of another program (it removes `VCENTER_PASSWORD` from its own).
  Session IDs stay in variables, never in files.
- Every TLS connection is verified: vCenter with this machine's CAs (or `--cacert`), the
  Supervisor's API endpoint with vCenter's trusted roots, and the plugin's server with the public
  key of the certificate it published.
- It takes the service's vSphere Namespace from vCenter's record of the installed service, and
  checks the Supervisor labels it as the service's, before it trusts the certificate published
  there.
- It warns about a `--toolbox-image` without a digest: users' tokens go into pods of that image.
- It logs out of every vCenter session it opened, also when it fails.

## Check it

```bash
make check     # shellcheck, and the script's usage
```
