# Supervisor Service

The Supervisor Service that runs the server of VKS Terminal for vCenter, and
[`install-vks-terminal`](install-vks-terminal), which installs it and registers the vSphere Client
plugin. The Supervisor deploys the service with kapp-controller into its own vSphere Namespace.

## Install or upgrade

A vCenter administrator runs `install-vks-terminal` from macOS or Linux, with bash, curl, jq and
openssl, on a machine that reaches vCenter and the Supervisor's API endpoint. From a
[GitHub release](https://github.com/b-team-hq/vks-terminal-vcenter/releases), download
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

| Command | What it does |
| --- | --- |
| `install` | Adds the service (`--package FILE`), installs or upgrades it, and registers the plugin |
| `register` | Registers the plugin again, for example after the service's address changed |
| `status` | Shows the service, its address and the plugin's registration |
| `uninstall` | Unregisters the plugin, deletes the toolbox pods, uninstalls the service and deletes the server's certificate; then deletes the service from vCenter, unless `--keep-service`. The Supervisor keeps the service's empty vSphere Namespace |

| Option | When |
| --- | --- |
| `--vcenter HOST` | Always: vCenter's name, as its certificate gives it |
| `--package FILE` | With `install`: the release's `supervisor-service.yaml` |
| `--supervisor NAME\|ID` | vCenter has more than one Supervisor |
| `--cacert FILE` | This machine does not trust vCenter's certificate: the CA certificates that do |
| `--vcenter-address ADDR` | The Supervisor cannot resolve vCenter's name: an address to reach it at |
| `--privilege PRIVILEGE` | Users need another vCenter privilege than `Namespaces.Manage` |
| `--toolbox-image IMAGE` | The users' toolbox pods should run another [VKS Terminal](https://github.com/b-team-hq/vks-terminal) toolbox image, pinned by digest |
| `--keep-service` | With `uninstall`: keep the service and its versions in vCenter |

The environment gives the user, `VCENTER_USER`, and the password, `VCENTER_PASSWORD`; without it,
the script asks for the password on the terminal. What it does with them, and how it verifies
every connection, is in [the security notes](../docs/security.md#the-installer).

## Files

| File | What it is |
| --- | --- |
| `install-vks-terminal` | The installer: bash, the one shell script in the project |
| `config/server.yaml` | What the Supervisor deploys: the server's Deployment, its LoadBalancer Service, its settings, and its service account with a Role limited to that vSphere Namespace |
| `config/values.yaml` | The settings, with their schema: the installer sets them; the Supervisor sets `namespace` |
| `build/supervisor-service.yaml` | The file vCenter takes: a PackageMetadata and a Package that carries `config/` inline, and the server's image by digest |
| `build/inputs.yaml` | What the build needs: the version and the image's digest reference |
| `test/values.yaml` | Settings shaped like the installer's and the Supervisor's, for the test |
| `test/expected.yaml` | What the Supervisor deploys with them |

The Package carries its templates inline, so the Supervisor fetches no image to install it.

## Build it

With [ytt](https://carvel.dev/ytt/):

```bash
make test                                            # renders config/ as the Supervisor would, compares it with test/expected.yaml
make release IMAGE=<repository>@sha256:<digest>      # dist/supervisor-service.yaml, for that image
make expected                                        # after an intended change to config/: review the diff
shellcheck install-vks-terminal                      # the installer, as CI checks it
```

The version is the project's, in `../VERSION`. A release builds the file for the image it
published.
