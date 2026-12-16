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

What a run was asked for goes to standard output: the report of `--status`, and the line an
install, a `--register` or a `--remove` ends with. What it does on the way goes to standard error:
each step, each wait, its questions, the inventory an install ends with, and what went wrong. A
call that vCenter refuses is one line: what the run could not do, the HTTP status, and the message
in the reply. A run that stops after its first change says what it leaves, and to run it again.

An install waits where vCenter needs time: up to 15 minutes for the Supervisor to configure the
service; while vCenter still checks a new version's signature; for up to 10 minutes while it still
deletes the vSphere Namespace the service had before, as it does straight after a `--remove`; for
up to 5 minutes while it is not ready for a service it was just given; and for a minute if it
reports a service just installed in ERROR, which can pass. vCenter's report that the service is
configured is not the end: given the version the Supervisor has already, vCenter goes on reporting
that for some seconds before it begins. So an install then waits, up to 15 minutes, until the
Supervisor runs the server with the settings it sent: the server's settings hold them, the server's
Deployment makes its pods for exactly those settings, and that pod is available with none from
before left. A setting that the install did not send, as after `--reset-settings`, has to be the
default of the Supervisor Service file that vCenter has for the version. An install that changes
nothing finds that at once. And the inventory an install ends with waits while vCenter is
configuring the service once more.

Each wait is limited by its number of tries and by the time they add up to, so a vCenter that is
slow to answer does not stretch it. A state that vCenter refuses this user (HTTP 401 or 403) ends a
wait at once, and one that cannot be read for a minute ends it too: neither is the service being
configured. What cannot be read is never taken for nothing: an answer that is not the list or the
record that was asked for stops the run, or is named as not checked.

`review_test.go` holds the tests that came of a review of the installer, each named for what it
found. Every reply in them is written in the test: nothing listens, and nothing is called.

## Build it

With podman, on macOS or Linux. Go runs in a container pinned by digest, without network access.

```bash
make check        # gofmt, go vet for Linux, macOS and Windows, and the unit tests
make build        # dist/install-vks-terminal_<system>_<machine>, for every system a release has it for
make test-build   # this machine's build: its version, and the licences in it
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

`make test-build` runs this machine's build as far as it goes without a vCenter: its version and
the licences in it. CI does the same with the build of each system, on that system, and asks each
for its help, except the build for macOS on Apple silicon (`Darwin_arm64`): GitHub's runners for it
queue for too long, so CI does not run it, and that build is untested.

A whole install, upgrade, status or remove needs a vCenter with a Supervisor. The repository has
no stand-in for one, so nothing here or in CI runs one: try a change to what the installer does
against a lab before it is released.
