# Supervisor Service

The Supervisor Service that runs the server of VKS Terminal for vCenter. A vSphere administrator
adds its file to vCenter and installs it on a Supervisor ([the installer](../installer/README.md)
does both); the Supervisor then deploys it with kapp-controller into the service's own vSphere
Namespace.

| File | What it is |
| --- | --- |
| `config/server.yaml` | What the Supervisor deploys: the server's Deployment, its LoadBalancer Service, its settings, and its service account with a Role limited to that vSphere Namespace |
| `config/values.yaml` | The settings, with their schema: the installer sets them; the Supervisor sets `namespace` |
| `build/supervisor-service.yaml` | The file vCenter takes: a PackageMetadata and a Package that carries `config/` inline, and the server's image by digest |
| `build/inputs.yaml` | What the build needs: the version and the image's digest reference |
| `test/values.yaml` | Settings shaped like the installer's and the Supervisor's, for the test |
| `test/expected.yaml` | What the Supervisor deploys with them |

The Package carries its templates inline, so the Supervisor fetches no image to install it. It is
not signed by Broadcom, so vCenter installs it as an unverified service.

## Build it

With [ytt](https://carvel.dev/ytt/):

```bash
make test                                            # renders config/ as the Supervisor would, compares it with test/expected.yaml
make release IMAGE=<repository>@sha256:<digest>      # dist/supervisor-service.yaml, for that image
make expected                                        # after an intended change to config/: review the diff
```

The version is the project's, in `../VERSION`. A release builds the file for the image it
published.
