# Installer

`install-vks-terminal`, the program a vCenter administrator runs to install, upgrade, show and
remove VKS Terminal for vCenter, from Linux, macOS or Windows. It is one file for each system,
with nothing to install beside it. The [README](../README.md#quickstart) says how to run it, and
[security](../docs/security.md#the-installer) what it trusts and what it asks.

| Package | What it does |
| --- | --- |
| `cmd/install-vks-terminal` | The run: its options, trusting vCenter, and `--install`, `--register`, `--status` and `--remove`, with the inventory of what the service made and the reader of the installed service's settings |
| `internal/console` | What it says and asks. Answers come from the terminal, never from standard input, and a password is not shown as it is typed |
| `internal/trust` | TLS: this machine's CAs, a CA file, a server known by its key, the certificates a server sends, and `--resolve` |
| `internal/vsphere` | vCenter's REST and VI/JSON APIs, and the user's sessions in them |
| `internal/kube` | The Supervisor's Kubernetes API, signed in as the vSphere administrator |
| `internal/release` | A file of a GitHub release, checked against the release's `SHA256SUMS` |
| `internal/doc` | Reads the JSON that vCenter and a Supervisor answer with |

It uses Go's standard library only: there are no modules to fetch, and none are vendored.

## Build it

With podman, on macOS or Linux. Go runs in a container pinned by digest, without network access.

```bash
make check        # gofmt, go vet for Linux, macOS and Windows, and the unit tests
make build        # dist/install-vks-terminal_<system>_<machine>, for every system a release has it for
make test-build   # this machine's build: its version, and the licences in it
make test         # this machine's build, whole, against a fake vCenter (needs python3 and openssl)
```

A build is named for what `uname -s` and `uname -m` say on the system it runs on, such as
`install-vks-terminal_Linux_x86_64` or `install-vks-terminal_Darwin_arm64`, so that one command
downloads the right one; the one for Windows is `install-vks-terminal_Windows_x86_64.exe`. The
same source gives the same bytes: CI builds twice and compares.

Each build has its version (`--version`, the project's, from `../VERSION`) and the licences of what
is in it (`--licenses`: this project's and Go's). An installer of a release installs that release:
it downloads the release's `supervisor-service.yaml` and checks it against the release's
`SHA256SUMS`. One built without the Makefile knows no release, and installs only with `--files`.

The builds are not signed with an Apple or a Microsoft certificate. A release's `SHA256SUMS` and
GitHub's build provenance (`gh attestation verify`) say that a file is the one the release
workflow built. A browser marks what it downloads, and macOS and Windows then refuse to run it
until the user allows it; `curl` leaves no such mark, which is why the README downloads with it.
Windows with Smart App Control on is reported to refuse a program that is not signed however it
arrived: there, run the Linux build in WSL.

## Test it

`make check` runs the unit tests of each package. They need no vCenter: the packages' servers are
made in the tests.

`make test` runs the built installer, whole, in the scenarios of
[`../test/installer`](../test/installer): a first install, upgrades that keep or reset the
settings, `--status`, `--register`, `--remove` with what it must leave and what it must report,
the questions it asks on a terminal and what it says without one, Ctrl-C, and what vCenter
refuses. `fake_vcenter.py` there is the vCenter, the Supervisor and the plugin's server. The
builds in `dist/test` are for these tests: they differ from a release's in one thing, that their
waits between tries take no time. CI runs the scenarios with the build of each system, on that
system.
