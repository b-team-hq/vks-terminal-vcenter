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
| The user's vSphere password | The server's memory, during one sign-in request | Until the request ends (cleared, best effort) | Sign in as the user anywhere |
| The vSphere Client session token | Each API request's header | One request; the clone made from it is logged out | Whatever the user can in vCenter, until the vSphere Client session ends |
| The user's Supervisor token | The server's memory, and the user's toolbox pod | Ten hours from sign-in at most; until sign-out (which deletes the pod), or an idle hour (`idleSignOutMinutes`) | Whatever the user can on the Supervisor |
| A token for each VKS cluster | The server's memory, and the user's toolbox pod | As the Supervisor token | Whatever the user can in that cluster |
| A terminal ticket | The server's memory, and the websocket URL | One minute, used once | Open the user's terminal |
| A direct session (only with `directAddress`) | The server's memory, and the page's memory | As the Supervisor token; a reload drops the page's copy | Act as the signed-in user on this server |
| The server's TLS key | The Secret `vks-terminal-vcenter-tls` | Until `--remove` | Answer as the server to vCenter's plugin proxy |

The pods keep tokens on a memory-backed volume, never on a disk. Credentials live in two places,
the server (the sign-in, which can supply new tokens) and the pod (the tokens kubectl uses), so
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

## Direct sign-in

Off unless `directAddress` is set ([how it works](architecture.md#direct-sign-in-for-the-users-of-vsphere-namespaces)).
It opens the terminal to users vCenter does not vouch for, so it changes what is trusted:

- **The Supervisor says who the user is**, once, at sign-in: the user is the subject of the token
  it returns for the user name and password. After that the browser proves it with a session, 32
  random bytes in a header, which the page keeps in memory only: no cookie, so another site cannot
  make the browser send it, and nothing in the browser's storage.
- **Who gets in:** a user who, with their own token, may list the clusters of at least one vSphere
  Namespace. View is enough. The server asks again every minute and signs out a user who lost a
  vSphere Namespace they had.
- **The user still acts as themselves**, with the same toolbox pod and the same limits as above.
- **The server's address is reachable by those users**, not only by vCenter: its sign-in form is
  open to whoever can reach the address. Five failed sign-ins in five minutes lock a user name, at
  most 16 sign-ins talk to the Supervisor at once, and at most 50 users are signed in this way.
- **The link is as trustworthy as its name.** Users are told to open the Deployment
  `open-vks-terminal`, and only the server can create or change one of that name in a vSphere
  Namespace: an admission policy refuses everyone else, a vSphere administrator included. The
  server's own rights to Deployments are limited by a second policy to that one, with no replicas
  and the configured address.

What it does not do yet, and what to weigh before turning it on:

- **A page that asks for SSO passwords.** The password goes to the server, as it does in the
  vSphere Client's way in, but here the user reached the page through a link, not through vCenter.
  The server's certificate is self-signed, so browsers warn until it is given one they trust; a
  user who learns to click through that warning can be sent to another page that looks the same.
- **Password guesses reach SSO through it.** Whoever can reach the address can try a user name
  and password, as they can at the Supervisor's own sign-in. The server counts failures by the name
  typed (five in five minutes), apart from the vSphere Client's sign-ins, so nobody locks a vSphere
  administrator out of the plugin from here; vCenter's own lockout policy for SSO users still
  applies to every try that reaches it.
- **A look-alike link.** Whoever may create Deployments in a vSphere Namespace (Edit) can create
  one under another name with another address in it. Only the name `open-vks-terminal` is
  protected: tell users that name.
- **Tokens outlive the access.** A user who lost a vSphere Namespace is signed out and their pod
  deleted within about a minute, but a cluster token they copied out before then still works until
  it expires, ten hours from sign-in at most. The Supervisor offers no way to revoke it.
- **Toolbox pods are not limited on the network.** They reach what pods in the service's vSphere
  Namespace reach. With vSphere administrators only, that was theirs to reach anyway; a View user
  now has a shell there.
- **More users in the shared vSphere Namespace.** The boundary above holds, and matters more: a
  user's tokens are only as safe as that vSphere Namespace.
- **A service that installs admission policies.** The package holds cluster-wide rights it did not
  need before: listing namespaces, and creating Deployments anywhere, held to the link by a policy
  it ships itself. If that policy were removed while the ClusterRole stayed, the service account
  could create any Deployment in any vSphere Namespace.

## The page

- **Nothing secret in it.** The page holds no settings and no credentials. It reads the session
  token from the vSphere Client SDK, which it loads from vCenter, and sends it only in a header to
  its own server.
- **Content-Security-Policy:** scripts and connections from the page's own origin only (vCenter's,
  through its plugin proxy, or the server's own with direct sign-in); styles and images from there, plus inline styles and `data:` images;
  framed only by that origin; no form targets, no base URL. The page is served `no-store`.
- **The ticket is in the websocket URL**, as browsers allow no headers there. It is valid for one
  minute and once. The server never logs a URL's query; vCenter's proxy may.

## The server

- Verifies vCenter and the Supervisor with vCenter's trusted roots, and serves TLS 1.2 or later.
- Limits requests: ten seconds for headers, thirty for a request, 64 KiB of headers, 8 KiB for a
  sign-in. A terminal clears the time limit once it opens.
- Limits load on vCenter and the Supervisor: at most 16 identity checks at once, and five failed
  sign-ins per user in five minutes, counting those under way.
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
  verified.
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
change them.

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
- **The toolbox image** is VKS Terminal's, with its own licences and third-party notices.
