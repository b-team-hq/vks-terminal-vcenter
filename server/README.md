# Server

The Go server of VKS Terminal for vCenter. It runs in the Supervisor Service, in the service's own
vSphere Namespace, and serves the vSphere Client page, its API and the terminal connection. The
[architecture](../docs/architecture.md) explains what it does for each request.

| Package | What it does |
| --- | --- |
| `cmd/vks-terminal-vcenter` | Reads the settings, makes or loads its TLS certificate, and serves HTTPS on port 8443 |
| `internal/app` | The HTTP side: the plugin's manifest and page, the API the page calls, the terminal connection |
| `internal/identity` | Who the user is, and whether they hold the required privilege: vCenter's session clone ticket and VI/JSON API |
| `internal/wcp` | The Supervisor's sign-in, `/wcp/login`, and the vSphere Namespaces and clusters a user sees |
| `internal/tokens` | The signed-in users' tokens, in memory only; terminal tickets; the sign-in limit |
| `internal/toolbox` | The users' toolbox pods: creating them, writing their tokens in, and their shell |
| `internal/kube` | A small client for the Supervisor's Kubernetes API, with its service account |
| `internal/certs` | The server's self-signed certificate, kept in a Secret and published in a ConfigMap |
| `internal/settings` | The settings the Supervisor Service passes in |
| `internal/webui` | The page (the plugin component's build) and the plugin's `plugin.json` |
| `internal/testpki` | Certificates for the tests |

It uses Go's standard library and one module, `golang.org/x/net` (its websocket package), vendored
in `vendor/`.

## Build it

With podman, on macOS or Linux. Go runs in a container pinned by digest, without network access.

```bash
make check        # gofmt, go vet and the tests
make image        # vks-terminal-vcenter:<version>, with the page built in (it builds ../plugin first)
make test-image   # its version, and a licence for everything in it
make check-setup KUBECTL=/path/to/kubectl [HELPER=/path/to/vks-terminal-kubeconfig]
                  # the setup script's tests with kubectl, which make check skips (the Go image has
                  # none), and with a build of the toolbox image's vks-terminal-kubeconfig if given
make check-shell SHELL_PROGRAM=/path/to/vks-terminal-shell DTACH=/usr/bin/dtach
                  # the shell's command with a build of the toolbox image's vks-terminal-shell, which
                  # make check skips (the Go image has neither it nor dtach)
```

`build/Containerfile` builds the image: a static binary on `scratch`, running as user 1000, with
the licences in `/licenses/`: this project's, Go's, each vendored module's and the page's bundled
packages. `make test-image` fails if a module in `vendor/modules.txt` has no licence there.
