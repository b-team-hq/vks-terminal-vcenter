# Security

What VKS Terminal for vCenter trusts, what it holds, and what it does not protect against. How the
parts work together is in [architecture.md](architecture.md).

## The user's identity, and nothing more

- **vCenter says who the user is, on every call.** The server takes no user name from the page: it
  clones the user's vSphere Client session, reads the name from vCenter, checks the required
  privilege (Namespaces.Manage unless set otherwise) on the root folder, and logs the clone out.
- **The user acts as themselves.** In the terminal, the Supervisor and the VKS clusters authorize
  every request with the user's own token, and their audit logs name the user. The server accepts
  a Supervisor token only if its subject is the user vCenter named.
- **No credential of its own** for vCenter or the Supervisor's sign-in. The server's service
  account has a Role in the service's own vSphere Namespace only (pods, their logs and exec, its
  own certificate's Secret and ConfigMap), and its token never reaches a toolbox pod.

## What it holds

| What | Where | For how long | What it can do |
| --- | --- | --- | --- |
| The user's vSphere password | The server's memory, during one sign-in | Until the sign-in ends: some seconds, 45 at most once the password is accepted (cleared, best effort) | Sign in as the user anywhere |
| The vSphere Client session token | Each API request's header | One request; the clone made from it is logged out | Whatever the user can in vCenter, until the vSphere Client session ends |
| The user's Supervisor token | The server's memory, and the user's toolbox pod | Ten hours from sign-in at most; until sign-out (which deletes the pod), or an idle hour (`idleSignOutMinutes`) | Whatever the user can on the Supervisor |
| A token for each VKS cluster | The server's memory, and the user's toolbox pod | As the Supervisor token | Whatever the user can in that cluster |
| A terminal ticket | The server's memory, and the websocket URL | One minute, used once | Open the user's terminal |
| The server's TLS key | The Secret `vks-terminal-vcenter-tls` | Until `--remove` | Answer as the server to vCenter's plugin proxy |

During that one sign-in the server sends the password to the Supervisor's `/wcp/login` more than once:
first for the user's Supervisor token, then, only if that was accepted, once for each VKS cluster, and
to list the vSphere Namespaces if vCenter does not. It goes nowhere else, and a wrong password is sent
once. Afterwards the server has tokens only, and cannot get another: a cluster made later, or one whose
token could not be had, needs a new sign-in
([why](architecture.md#signing-in-to-the-supervisor)).

While a user's terminal is open, the server lists VKS clusters with the user's Supervisor token every three
minutes, to say when there is a new one. The Supervisor's audit log names the user for that. It does not
count as use: the idle sign-out comes all the same.

The pods keep tokens on a memory-backed volume, never on a disk. Credentials live in two places,
the server (the sign-in's tokens, which it gives any toolbox pod of the user's) and the pod (the tokens kubectl uses), so
signing out ends both: by hand (**Sign out and delete toolbox**), after the idle time or at expiry,
the server forgets the sign-in, ends the user's open terminals, removes the tokens from the pod and
deletes the pod, which ends any program that had read them. A toolbox pod exists only while its
user is signed in: a server restart forgets every sign-in, and the server then deletes every pod
whose user is not signed in. A pod whose host stops answering (state Unknown) cannot be reached or
wiped: signing out says the pod may still hold the tokens, and the server keeps trying to delete it.

Signing out does not revoke the tokens at the Supervisor, which offers no way to: a copy taken
before then (by a program in the pod, or by someone who could exec into it) still works until it
expires, ten hours from sign-in at most.

## The service's vSphere Namespace is the boundary

Every user's toolbox pod runs in the service's vSphere Namespace. A pod per user keeps files and
shell history apart by accident, not by design: the server's service account may exec into every
pod there, and so may anyone with rights to exec into pods in that vSphere Namespace. They can read
every signed-in user's tokens. Grant nobody rights in it.

Within it, the server checks the pods it uses: a pod with the user's pod name that is not annotated
for that user is refused for the terminal, sign-out and deletion, so the server writes no tokens
into it. The setup script writes only the files it knows, into its own folder and the kubeconfig.

Signing out deletes the pod, so no program in it outlives the sign-out with the tokens it read.

**Uploads add no access.** The server sends an upload only to the signed-in user's own pod (by
the name it gives it, and its annotation), never to a pod the page names, and the program in the
pod writes only in the home folder (`os.Root`: no `..` or symlink escapes), as the pod's user,
replacing a file only when the user clicks Replace. A user who can type in the terminal could
already paste a file in; uploads make bringing in a program easier, which the pod's lack of
privileges bounds. Nothing scans uploaded files. The Supervisor's audit log names the server's
service account for the exec, not the user, so the server logs every upload by user name.

## The page

- **Nothing secret in it.** The page holds no settings and no credentials. It reads the session
  token from the vSphere Client SDK, which it loads from vCenter, and sends it only in a header to
  its own server.
- **Content-Security-Policy:** scripts and connections from the page's own origin only (vCenter's,
  through its plugin proxy); styles and images from there, plus inline styles and `data:` images;
  framed only by that origin; no form targets, no base URL. The page is served `no-store`.
- **The ticket is in the websocket URL**, as browsers allow no headers there. It is valid for one
  minute and once. The server never logs a URL's query; vCenter's proxy may.

## The server

- Verifies vCenter and the Supervisor with vCenter's trusted roots, and serves TLS 1.2 or later.
  With `supervisorCA`, those CAs verify the Supervisor's API endpoint as well, at the name
  `supervisorAddress` gives, and nothing else: not vCenter. A user's password goes to whatever
  they sign for that name, so the setting takes the smallest set that verifies the endpoint.
- Limits requests: ten seconds for headers, thirty for a request, 64 KiB of headers, 8 KiB for a
  sign-in. A terminal clears the time limit once it opens.
- Limits load on vCenter and the Supervisor: at most 16 identity checks at once, and five failed
  sign-ins per user in five minutes, counting those under way. A sign-in asks for at most four
  clusters' tokens at a time.
- Logs requests by method, path and status, and sign-ins, terminals and uploads by user name:
  never passwords, tokens, session tokens, tickets, what the terminal carries or what a file holds.
- Takes an upload's body as it streams, with no size limit of its own (the pod's room is the
  limit, checked first), one upload at a time per user, and ends one that pauses for two minutes.
- Runs as user 1000, with a read-only root filesystem, no capabilities and no privilege escalation,
  from an image with nothing but the server and its licences.

## The installer

`install-vks-terminal` signs in as a vCenter administrator. It reads the password on the terminal,
without showing it, or from `VSPHERE_PASSWORD`, which it removes from its environment at once. It
makes its requests itself and starts no other program, so the password and the session IDs stay in
its memory: never on a command line or in a file. It signs its vCenter sessions out when it ends,
however it ends, Ctrl-C included (a `kill -9` or a crash leaves them to expire). The Supervisor has
no documented way to end the session the installer signs in to it with: that session expires on
its own, after hours, so run the installer only on a machine you trust.

It asks its questions on the terminal, never on its standard input, and changes nothing until you
answer yes to what it is about to do; `--yes` answers that for unattended runs. Where there is no
terminal it asks nothing, and says what to pass instead. `VSPHERE_PASSWORD`, if you set it, is in
your shell's session, which is yours: set it only in a session you close, or let the installer ask.
An empty answer to "which Supervisor" names none: a run is about one Supervisor, and `--yes` does
not choose it.

`--remove` deletes data: every user's toolbox pod, with the files in it, and the Supervisor then
deletes the service's vSphere Namespace with anything else that is in it. Its question says so
before anything is deleted, and it is read first: a toolbox list, a plugin registration or a
service record that cannot be read stops the run with nothing changed. In a vSphere Namespace that
the Supervisor keeps, the installer deletes only what is shown to be VKS Terminal's, by an
install's own type and name, an owner reference, or a toolbox pod's label and user, and each object
by its UID, so never another object that has the name by then. A label or a name like VKS
Terminal's is not enough: anyone who can write to the vSphere Namespace can set those, so such an
object is listed and left
([what it makes and removes](architecture.md#what-the-installer-makes-and-removes)).

The file `--files DIR` gives is held against this product before vCenter is given it: vCenter makes
whatever service a file names, so a file with another service's Package, a second Package, or any
other kind of object is refused.

It is one program for each system, built from [installer](../installer/README.md) with Go's
standard library and nothing else. It is the same on macOS, Linux and Windows: the same options,
questions and checks. It is not signed with an Apple or a Microsoft certificate; what says that a
file is the release's is [below](#building-and-releasing).

It verifies every TLS connection, and downloads only over HTTPS, redirects included. It connects
through the proxy that `HTTPS_PROXY` names, if one is set and `NO_PROXY` does not except the host:
the proxy then resolves the names, and `--resolve` applies only to hosts the installer connects to
itself. What it verifies is the same:

- vCenter with this machine's CAs, or `--ca`. Otherwise it reads vCenter's CA list
  (`/certs/download.zip`, which needs no login) without verifying it, finds the root CA that
  signs vCenter's certificate, and trusts it only once you have checked its name and SHA-256
  fingerprint. `--yes` does not answer that question.
- The Supervisor with vCenter's trusted root certificates, read from vCenter's API once vCenter is
  verified; and with the CA certificates of `--supervisor-ca`, if it is given or the installed
  service has them, at the name of `--supervisor-address`. The administrator's password goes
  there, as it goes to the endpoint's address without them.
- The server by pinning the key of the certificate the server published in its vSphere Namespace.
  It finds that vSphere Namespace in vCenter's record of the installed service and checks the
  Supervisor labels it as the service's, rather than trusting a name.

The Supervisor Service is not signed by Broadcom, so vCenter installs it only as unverified. What it
applies on the Supervisor is the release's `supervisor-service.yaml`, which names the server's image
by digest. The installer downloads it from its own release and checks it against that release's
`SHA256SUMS`: both come from GitHub, so the check catches a damaged download, not a changed
release. Trusting a release is trusting GitHub and whoever can publish to this repository. The
toolbox image is pinned by digest too: the installer refuses a `--toolbox-image` without one, and
so do the Supervisor Service's values and the server. A toolbox pod whose spec names another image (one made
before an upgrade) gets none of the user's tokens: it is kept, so that the user does not lose its
files and shell unasked, and opens without them until the user deletes it. The server checks just before it writes a user's tokens that the pod is still the
one it checked (the same UID). It also compares the digest a pod reports running, but a vSphere
Pod reports none: its `imageID` is not a digest (on VCF 9.1 it reads like
`vks-terminal-5345aed…-v28253`), so on a Supervisor the spec's image is what is checked.

## Interfaces it depends on

The Supervisor's `/wcp/login` and `/wcp/workloads` are not documented for clients other than
VMware's own ([architecture.md](architecture.md#interfaces-it-depends-on)). A later release may
change them. The server uses them as VMware's clients do, with the password, and only during a sign-in;
when one fails, the page gives the command of the VCF CLI that does the same.

## Building and releasing

- Go builds offline (`--network none`), in a Go image pinned by digest: the server from the
  vendored modules, the installer from Go's standard library alone. The installer builds to the
  same bytes each time: CI builds it twice and compares.
- The page builds from `package-lock.json` with `npm ci --ignore-scripts`, so no package runs code
  at install; its bundled packages are listed with their licences.
- GitHub Actions are pinned by commit, and ytt by checksum.
- A release builds and tests with read-only permissions. Only the job that publishes the image and
  the release can write, and it runs only podman, ytt, imgpkg, gh and GitHub's
  attest-build-provenance action, on the image the build job saved. The build job runs in the
  GitHub environment `release`: with a required reviewer set there, nothing builds until they
  approve the run.
- The publish job cannot tell a build job's honest image from one a compromised build step
  replaced: the read-only build keeps a compromised dependency from taking the token, not from
  changing what it builds. Pinned dependencies and offline builds are what guard that.
- The release's `SHA256SUMS` covers its files, and the publish job attests the image and those
  files with GitHub's build provenance: `gh attestation verify oci://IMAGE@DIGEST --repo
  b-team-hq/vks-terminal-vcenter` (or `gh attestation verify FILE --repo …`) shows that this
  repository's release workflow published it.
- The installers are not signed with an Apple or a Microsoft certificate, so macOS and Windows do
  not vouch for them: the attestation above is what does, for example
  `gh attestation verify install-vks-terminal_Linux_x86_64 --repo b-team-hq/vks-terminal-vcenter`
  on the file as downloaded.

## Licences and third-party code

- **VKS Terminal for vCenter** is Broadcom's, under the Apache License 2.0
  ([LICENSE](../LICENSE), [NOTICE](../NOTICE)). The image carries both in `/licenses/`.
- **The server** uses Go's standard library and `golang.org/x/net` (BSD-3-Clause); the image
  carries their licences.
- **The installer** uses Go's standard library only, and carries this project's licence and Go's:
  `install-vks-terminal --licenses` prints them.
- **The page** bundles xterm.js and its fit, Unicode 11 and WebGL add-ons (MIT), listed with
  their licences in `THIRD-PARTY.txt`.
- **No VMware or Broadcom SDK code.** The vSphere Client SDK (`htmlClientSdk.js`) is loaded from
  vCenter at run time and is not in this repository or its image. The server talks to vCenter's
  and the Supervisor's HTTP APIs directly, with no vSphere SDK.
- **The toolbox image** is the VKS Terminal toolbox's
  ([vks-terminal-toolbox](https://github.com/b-team-hq/vks-terminal-toolbox)), with its own licences and
  third-party notices. An image of your own (`--toolbox-image`) is yours to vouch for: its pods get
  each user's Supervisor and cluster tokens, and nothing here checks what is in it, who built it,
  or that it has an attestation. It is named by its digest, so a later push cannot change what runs.
