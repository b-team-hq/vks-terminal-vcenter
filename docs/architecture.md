# Architecture

VKS Terminal for vCenter has three parts at run time:

- **The server** ([`server/`](../server/README.md)): one Go program in a Supervisor Service
  ([`supervisor-service/`](../supervisor-service/README.md)), in the service's own vSphere
  Namespace (`svc-vks-terminal-vcenter-…`). It serves the page and its API on port 8443, behind a
  LoadBalancer Service on port 443.
- **The page** ([`plugin/`](../plugin/README.md)): a vSphere Client remote plugin view, built with
  xterm.js and embedded in the server. The vSphere Client shows it in an iframe and proxies its
  requests through vCenter.
- **The toolbox pods**: one per user, from a
  [VKS Terminal toolbox](https://github.com/b-team-hq/vks-terminal-toolbox) image, or one of the
  administrator's own that keeps the [toolbox contract](https://github.com/b-team-hq/vks-terminal-toolbox/blob/main/docs/contract.md), in the service's
  vSphere Namespace. The user's shell runs there.

The installer, [`install-vks-terminal`](../README.md#what-the-installer-does), installs the
service and registers the plugin with vCenter's ExtensionManager.

```text
browser ──▶ vCenter (vSphere Client, plugin proxy) ──▶ server :443 ──▶ vCenter APIs (who is this?)
                                                          │      └──▶ Supervisor /wcp/login (tokens)
                                                          └──▶ Supervisor Kubernetes API ──▶ toolbox pod (exec)
toolbox pod ──▶ Supervisor and VKS cluster APIs, with the user's own tokens
```

## Who the user is

Every API call from the page carries the vSphere Client's session token, which the page gets from
the vSphere Client SDK (`getSessionInfo`), in the `X-VC-Session` header. For each call, the server:

1. asks vCenter for a clone ticket of that session (`POST /api/ui/vcenter/session/clone-ticket`);
2. opens a session of its own with the ticket (`SessionManager.CloneSession`, VI/JSON), which
   tells it the user's name;
3. checks the user holds the required privilege on the root folder (`HasPrivilegeOnEntity`;
   **Namespaces.Manage** unless set otherwise);
4. logs that session out.

So the server acts only for a user vCenter vouches for right now, and only for a user with the
privilege. A page that reloads gets a new token; one that vCenter no longer accepts is refused.
At most 16 checks talk to vCenter at once; the rest wait. The [security notes](security.md) say
what this does and does not protect.

## Signing in to the Supervisor

vCenter cannot hand the server a Supervisor token for the user, so the user signs in once:

1. The page sends the password to the server (`POST /api/signin`) over the vCenter proxy's TLS
   connection, base64-encoded in JSON so that it decodes into a buffer the server can clear.
2. The server sends it to the Supervisor's `/wcp/login` (the API `kubectl vsphere login` uses),
   with the user's name from vCenter. Once the steps below are done, it clears the request body and
   the decoded password. It never logs or stores the password. Clearing is best effort: Go's TLS and HTTP code hold their
   own copies in buffers the server does not control, until the memory is reused.
3. The Supervisor returns a JWT for the user, valid ten hours. The server checks its subject is the
   vCenter user, and keeps it **in memory only**, keyed by user.
4. The server lists the user's vSphere Namespaces, from vCenter (`GET
   /api/vcenter/namespaces-user/namespaces`, with a clone of the user's session). vCenter does that
   only for a user with the **Namespaces.ListAccess** privilege: for others, the server asks the
   Supervisor's `/wcp/workloads`, with the password.
5. It lists the VKS clusters in them, from the Supervisor's Kubernetes API with the user's Supervisor
   token, and gets a token for each from `/wcp/login`, with the password and the cluster's name, four
   at a time. These tokens stay in memory too. Steps 4 and 5 have 45 seconds in all.

**The password gets every token, at the sign-in.** `/wcp/login` also takes the Supervisor token in place
of the password, but not dependably. The login service behind it runs a pod on each control plane node,
and each pod keeps the sign-ins that it took itself, in its own memory, for some minutes. On a Supervisor
with three control plane nodes, a request with the token can reach a pod that does not know the user
("could not login with signer"); on any Supervisor, such requests fail about a quarter of an hour after
the sign-in ("invalid credentials"). Any pod takes the password, at any time. At the Supervisor's
Kubernetes API, the Supervisor token is good until it expires.

So a reconnection asks the login service for nothing: a new toolbox pod gets the tokens the sign-in
got. What the sign-in could not get, the page says in a line that opens to the Supervisor's own answers
and the VCF CLI's command for a cluster (`vcf context create`), which is the documented way to sign in
to one. The log has the answers too. Signing in again, which `POST /api/signin` allows at any time, asks
for everything anew and keeps the toolbox pod.

**New clusters.** While a terminal is open, the server looks for VKS clusters that the user's sign-in does
not know: once as it opens, then every three minutes, at the Supervisor's Kubernetes API with the user's
Supervisor token. It reads the clusters of every vSphere Namespace if the user may list them so, as an
administrator may, or those of the vSphere Namespaces the sign-in listed. So another user hears of a
cluster in a vSphere Namespace made since only after signing in again. It knows clusters by UID, so one
made again under the same name is new, and it waits for a cluster's control plane to come up. It cannot get
the cluster's token without the password: the page offers **Sign in again**, whose form opens over the
terminal, and the shell goes on meanwhile.

Five failed sign-ins in five minutes lock a user's sign-in for the rest of the five minutes; sign-ins
still under way count as failures until they end, so parallel tries cannot get past the limit.
**Sign out and delete toolbox.** A user's credentials live in two places, so ending a session takes
both. The server holds the user's sign-in (the Supervisor token) and writes fresh tokens into any
toolbox pod of theirs: deleting the pod alone would let anyone at the browser get a new, signed-in
toolbox without the password. The pod holds the tokens kubectl uses, and its programs may have read
them: forgetting the sign-in alone would leave those running until the tokens expire. So the one
button, and every automatic sign-out below, does both, in this order:

1. The server drops the user's tokens and ends their open terminal connections (in every tab).
2. If the pod runs, the server removes the tokens from it (the setup script, with no files; at most
   10 seconds), so that a pod slow to go holds none.
3. The server deletes the pod with a precondition on its UID, so it can delete only the pod it read,
   never one made since under the same name. Its files, shell and programs go with it.

The page clears its terminal, scrollback included, whenever it asks for the password again, so
the output of a session that ended stays with it. A toolbox pod therefore exists only while its user is signed in. A setup and a sign-out of the same
user take turns: a terminal that read the token before the sign-out finds it gone when its turn
comes, and writes nothing, so a sign-out cannot be undone by a connection that was opening at the
time. A setup that was already writing when the user signed out finishes first, records nothing, and
the sign-out then deletes the pod. The server remembers a pod's setup by a digest of the token, never
the token itself.

**Idle sign-out.** A user who has neither opened a terminal nor typed in one for
`idleSignOutMinutes` (60 unless set; 0 turns it off) is signed out the same way, and their pod is
deleted: the server checks every minute. Output alone does not count, so a long `kubectl logs -f`
or a job that nobody types into ends with a sign-out, and the job with the pod. Deleting one
user's pod can hold up the next user's turn, so the server looks again when it comes: a user who has
typed or signed in again by then stays signed in.

**Expiry.** When a user's Supervisor token runs out (within a minute of its expiry), the server
signs the user out the same way, within a minute, whether or not they are typing and even with
idle sign-out off: an open terminal could no longer reach the Supervisor or the clusters, so it
ends and asks for a new sign-in rather than look usable.

A server restart drops everyone's tokens from the server: users sign in again. When it starts, and
every minute after, the server deletes every toolbox pod whose user is not signed in; after a
restart that is all of them.

A deletion that fails (the API refuses it, the pod's host is not answering) is not given up: the
user is signed out all the same, the page says the pod is not deleted yet (and whether it may still
hold the tokens) and offers **Try deleting again**, and the server's minute pass tries again until
the pod is gone or the user has signed in again (their pod is then theirs, and **Try deleting again**
in a page still open leaves it alone). A pod still being
deleted five minutes after it was asked to is logged on each pass ("could not remove the toolbox pod
of ..."), so the server's log shows what is outstanding. A pod whose host never answers again keeps
any tokens it was not wiped of until they expire or the pod is gone.

## The toolbox pod

The server's service account creates each user's pod (`toolbox-<user>-<hash>`) in the service's
vSphere Namespace. The pod:

- runs as UID 1000 with a read-only root filesystem, no capabilities, no service account token and
  no service links;
- has limits of 2 CPUs, 2 GiB of memory and 4 GiB of ephemeral storage, and requests nothing;
- keeps its tokens in `/var/lib/vks-terminal`, a memory-backed `emptyDir` (16 MiB): the tokens
  never reach a disk;
- is replaced only when it has stopped (Failed or Succeeded), when its files and shells are gone
  already, or when it reports running another digest than its spec names. A pod made before the toolbox image changed (an upgrade, or `--toolbox-image`) is kept,
  with the user's files and shells, but gets none of the user's tokens (only a pod of the current
  image does): the page says so, and **Sign out and delete toolbox**, then signing in again, moves
  the user to the current image.

The server waits until the toolbox says that it is ready: the line `vks-terminal: ready` in the
pod's log. A toolbox image from 0.14.0 on also names the
[toolbox contract](https://github.com/b-team-hq/vks-terminal-toolbox/blob/main/docs/contract.md)
it keeps, in a line `vks-terminal: contract N` before that one. This server runs toolboxes of
contract 1, and the images from before the contract had a number, which print no such line. A
ready toolbox of another contract (a `--toolbox-image` made for a newer VKS Terminal for vCenter)
gets no tokens and no shell: the page says which contract the image keeps, and that whoever manages
the service has to upgrade it or use a toolbox image made for this version.

Before a shell starts, and whenever the user's tokens changed, the server execs a setup script in
the pod and sends the files over the exec's stdin: the Supervisor token and CA, each cluster's
token and CA, and a kubeconfig whose users point at those files (`tokenFile`), so the kubeconfig
itself holds no token. The files are mode 600, and each cluster's are named after the cluster
(`cluster-<hash of its vSphere Namespace and name>`), never after its place in a list. The script
writes each file whole (a new file, then a rename), the kubeconfig last, then removes the tokens
of clusters that are gone.

The new kubeconfig takes over the user's current context, and the namespace the user chose for each
context that is still there, before it is renamed into place. A command that runs during a setup,
or after one that was interrupted, therefore finds the old kubeconfig or the new one, both with the
user's choices, and never the new one's defaults. If the current context is gone (its
cluster was deleted, or the user lost access to it), the current context still names it, so
kubectl refuses to run (`context was not found for specified context`) until the user picks one
with `kubectl config use-context` or passes `--context`: it never moves the user's next command to
another cluster on its own. It also keeps the namespace the user chose for each context that is
still there (with `kubens`, or `kubectl config set-context --namespace`). Other changes to the
kubeconfig, such as a context renamed with `kubectx new=old`, do not survive the next setup.

The script has the toolbox image's `vks-terminal-kubeconfig replace` carry these choices over and
rename the new kubeconfig into place
([what it does](https://github.com/b-team-hq/vks-terminal-toolbox/blob/main/docs/toolbox.md#vks-terminal-kubeconfig)).
It holds kubectl's lock on the kubeconfig meanwhile, so a `kubectl config` command the user runs
during a setup either fails (`file exists`) or is kept; it never writes the old contexts back over the
new ones. kubectx and kubens take no lock, so it reads the old kubeconfig again if they changed it. A
toolbox image from before that program (the default one still is, and a `--toolbox-image` can be),
or one whose program has no `replace` (exit status 2), works as before: the script then does it
itself, with kubectl, without the lock. If the program is there and fails, the setup fails and the
old kubeconfig stays. Neither reads the user's kuberc, whose defaults could hide contexts. CI runs the
script's tests both ways, with the program built from the vks-terminal-toolbox commit that
`.github/workflows/ci.yml` names.

Only an answer takes a context away: a vSphere Namespace that is no longer listed, or one whose
clusters the user may not list (403) or that has none (404). What a new sign-in cannot read (an error or
a timeout, listing the vSphere Namespaces, a vSphere Namespace's clusters or a cluster's token) is not
taken to be gone: its contexts stay, with the tokens of the sign-in before, and the page warns.

The pod reaches the Supervisor at `$KUBERNETES_SERVICE_HOST:$KUBERNETES_SERVICE_PORT`, with the
Supervisor's own CA, and each cluster at the address `/wcp/login` gave for it.

What the user does in the shell, the user does as themselves: the Supervisor and the clusters
authorize every request with the user's own token. The service account's rights (below) are never
in the pod.

## The terminal connection

1. The page asks for a one-time ticket (`POST /api/ticket`, valid one minute), then opens a
   websocket at `/api/terminal?ticket=…&rows=…&cols=…` through the vCenter proxy.
2. The server redeems the ticket, makes sure the user's pod exists and is ready (reporting
   progress), runs the setup when needed, and execs the shell: the toolbox image's
   `vks-terminal-shell USER ROWS COLS`, the same command VKS Terminal's page runs. `dtach` keeps
   the shell alive between connections; the command sets its size, ends the shell's other
   connections and makes it redraw. The server asks each pod once whether it has the program
   (`vks-terminal-shell --version`); a toolbox image from before it gets the script that did the
   same job with `ps`, `setsid` and `stty`.
3. Binary frames carry the terminal's bytes both ways; text frames carry JSON messages from the
   server (`progress`, `notice`, `open`, `exit`, `ping`). A `notice` is a warning with an id, which
   the page keeps on show, with its details a click away, until the server sends that id without a
   text. Both sides send a keepalive every 30 seconds.

A vSphere Pod cannot resize a connected exec, so the page reconnects at the new size when its frame
changes size, back to the same shell.

What is typed or pasted while the terminal is not connected (opening, reconnecting, closed) is
dropped, never kept for later, and the status line says so. For half a second after the shell is
back, input is still dropped: the pod's terminal holds keys until the shell has attached, and would
otherwise give the shell the end of a word whose start was dropped.

## Uploads

**Upload files**, or files dropped on the terminal, go through the server to
`vks-terminal-files put` in the user's pod (the toolbox image's, from vks-terminal-toolbox's
`auth/cmd/vks-terminal-files`; [its protocol](https://github.com/b-team-hq/vks-terminal-vcfa/blob/main/docs/architecture.md#uploads)):

1. For each file, the page first asks `POST /api/upload?name=…&dir=…&check=true&size=…` with no
   body: the pod answers whether it would take the file (its name, a file it would replace, the
   room left), and reads nothing. A refusal halfway through a large request could reach the browser
   only as a broken connection, so the page asks before it sends. A file that exists is offered
   for **Replace**.
2. Then `POST /api/upload?name=…&dir=…&replace=…`, with the file as the body (the browser streams
   it from disk, and reports progress). The server execs `vks-terminal-files put` in the user's own
   pod, by the name it gives that user's pod and only if the pod is the user's (annotation) and
   running, sends the header line, waits for `ready`, then copies the body in 32 KiB frames. The
   answer is the pod's last line: 200 when the file is in place, 409 for a file that exists or a
   pod without the program, 507 when it does not fit, 502 when the connection failed.

The server allows one upload at a time per user, moves the request's read deadline on while bytes
arrive (two minutes without one ends it), and counts an upload as activity for the idle sign-out.
In the pod, the program writes only through an `os.Root` on the home folder, checks the room
(free space and the home folder's 2 GiB) before the first byte, and writes under a temporary name
before the file gets its own.

## What the service may do

The service's Role, in its own vSphere Namespace only:

| Resource | Verbs | Why |
| --- | --- | --- |
| pods | get, list, create, delete | the toolbox pods; list only at start, to remove tokens a restart left behind |
| pods/log | get | the pod's ready line |
| pods/exec | create, get | the setup and the shell |
| secrets | create; get on `vks-terminal-vcenter-tls` | its TLS key, generated once |
| configmaps | create; get, update on `vks-terminal-vcenter-certificate` | its certificate, for the installer |

The server reads vCenter's and the Supervisor's APIs only as the user (their session, their
tokens), never with credentials of its own.

## Certificates

The server generates a self-signed RSA-3072 certificate on first start, keeps it in the Secret
`vks-terminal-vcenter-tls`, and publishes the certificate (not the key) in the ConfigMap
`vks-terminal-vcenter-certificate`. The installer reads that ConfigMap through the
Supervisor's API, connects to the server pinning that certificate's key, and registers the plugin
with the certificate, which vCenter then pins for every proxied request. It finds the service's
vSphere Namespace in vCenter's record of the installed service, and checks the Supervisor labels
that namespace with the service's ID (`appplatform.vmware.com/serviceId`).

The server verifies vCenter and the Supervisor's API endpoint with vCenter's trusted root
certificates, which the installer reads from vCenter and puts in the settings. It reaches the
Supervisor at the address vCenter gives for its API endpoint. Where that endpoint has a
certificate for a DNS name alone, or from a CA that vCenter does not list, `supervisorAddress`
is the name to reach it at and `supervisorCA` the CA certificates that verify it there besides
vCenter's. They cover the server's calls to the endpoint, which are those of a sign-in
(`/wcp/login` and `/wcp/workloads`), and do not verify vCenter. The installer signs in to the Supervisor the same way, and reads both
from vCenter's record of the installed service on an upgrade, `--register`, `--status` and
`--remove`.

## Settings

The installer writes the service's settings; the Supervisor passes them to the package.

| Setting | Default | What |
| --- | --- | --- |
| `vcenter.host` | `--vcenter` | vCenter's name, as its certificate gives it |
| `vcenter.address` | none | where to reach vCenter, if the Supervisor cannot resolve its name (`--vcenter-address`) |
| `vcenter.caBundle` | vCenter's trusted roots | verifies vCenter and the Supervisor's API endpoint |
| `supervisor.endpoint` | the Supervisor's API endpoint | where to sign users in |
| `supervisorAddress` | none | the name to sign users in at instead, where the endpoint's certificate is for a DNS name alone (`--supervisor-address`) |
| `supervisorCA` | none | CA certificates that verify the endpoint besides vCenter's trusted roots, and nothing else (`--supervisor-ca`) |
| `requiredPrivilege` | `Namespaces.Manage` | the privilege a user needs on the root folder (`--privilege`) |
| `toolboxImage` | the VKS Terminal toolbox for Kubernetes 1.36, by digest | the toolbox pods' image (`--toolbox-image`): that one, another of vks-terminal-toolbox's, or one of your own ([Build your own toolbox image](https://github.com/b-team-hq/vks-terminal-toolbox/blob/main/docs/build-your-own.md)) |
| `idleSignOutMinutes` | 60 | minutes without opening a terminal or typing in one before a user is signed out; 0 never (`--idle-sign-out`) |

## What the installer makes and removes

Everything VKS Terminal for vCenter makes is in one of two places, and the installer can read both
whole:

| Where | What | Made by | Found by |
| --- | --- | --- | --- |
| vCenter | the vSphere Client plugin | the installer (`RegisterExtension`) | its extension key, `com.github.b-team-hq.vks-terminal-vcenter` |
| vCenter | the Supervisor Service and each of its versions | the installer | its ID, `vks-terminal-vcenter.b-team-hq.github.io` |
| vCenter | the service installed on a Supervisor | the installer | the ID, on each Supervisor |
| The Supervisor | the service's vSphere Namespace | the Supervisor, when it installs the service | the label `appplatform.vmware.com/serviceId` |
| The vSphere Namespace | the package's objects (Deployment, Service, ServiceAccount, Role, RoleBinding, settings ConfigMap) | the Supervisor, from the package | its type and its name, which an install gives it: `vks-terminal-vcenter`, and `vks-terminal-vcenter-settings` |
| The vSphere Namespace | what Kubernetes makes for them (ReplicaSet, the server's pod, Endpoints, EndpointSlice) | Kubernetes | its owner reference: to the Deployment or the Service `vks-terminal-vcenter` by name, or by UID to an object that is VKS Terminal's (the server's pod is its ReplicaSet's); the Endpoints by the Service's name |
| The vSphere Namespace | the TLS Secret and the certificate ConfigMap | the server | its type and its name: `vks-terminal-vcenter-tls`, `vks-terminal-vcenter-certificate` |
| The vSphere Namespace | the users' toolbox pods | the server | the label `app.kubernetes.io/name: vks-terminal-vcenter-toolbox` with the annotation that names its user, as the server finds them itself |
| The vSphere Namespace | a Package for each version of the service that vCenter has | vCenter | its type, `packages.data.packaging.carvel.dev` (or `packagemetadatas`), and a name that starts with the service's ID |

`--status` shows all of it: whether each Supervisor has the service, the service and its versions in
vCenter, the plugin, and every object in the vSphere Namespace, of every type the Supervisor's API
can list there (its API discovery), sorted into VKS Terminal's, vCenter's own for the service, and
the rest. Events are left out: they are a record, and expire. A type that cannot be listed is named,
never taken to be empty: that holds for an answer that is not a list of objects with names too,
whatever its HTTP status.

An object is VKS Terminal's only if something shows that it is: one of the rows above. An object
that only has the label `app.kubernetes.io/part-of: vks-terminal-vcenter`, or a name that starts
with `vks-terminal-vcenter`, is not shown to be: anyone who can write to the vSphere Namespace can
give an object those. Such objects are listed apart ("Not shown to be VKS Terminal for vCenter's"),
not counted as VKS Terminal's, and never deleted by the installer; if one is yours to delete, delete
it by hand.

An install ends with the same inventory, held against what an install makes: the service
`CONFIGURED` at the installed version on the Supervisor, that version in vCenter, the plugin
registered at that version and at the server's address, and in the vSphere Namespace each object of
the table above that has a name of its own, with a pod of the server, and the server running with
the settings this install sent (below). It lists VKS Terminal's objects and vCenter's, counts the
rest, says what is new and what is gone since before the run, and lists apart what only has a
label or a name like VKS Terminal's. If something an install makes is not there, or a type
that VKS Terminal makes cannot be listed, the install exits 1, with the service installed and what
differs listed: what `--remove` later removes is what this inventory finds, so an install that
cannot be read whole says so at once. An install signs in to the Supervisor before it changes
anything, for the inventory of what was there before; a vSphere Namespace that the Supervisor is
still deleting then is the one a removed service had, and is not held against the new one.

vCenter's report that the service is `CONFIGURED` does not say that an install's settings are in
place: given the version the Supervisor has, vCenter goes on reporting it for some seconds before
it begins, and everything an install makes is there from before. So an install waits, 15 minutes at
most, for what the Supervisor has: the ConfigMap `vks-terminal-vcenter-settings` holds every
setting the install sent; the Deployment's pod template carries the SHA-256 of exactly those
settings (the annotation `vks-terminal-vcenter.b-team-hq.github.io/settings`, which the package
sets so that a change makes a new pod); and the Deployment's status shows that pod available, with
none from before left. Only then does it look for the server and register the plugin. An install
that changes nothing finds all of that at once.

The privilege, the idle sign-out and the toolbox image are sent only if an option gives them or an
upgrade keeps them. One that is not sent, as after `--reset-settings`, has to be the package's
default in that ConfigMap: until the Supervisor has taken the install up, the server still runs
with the setting from before, and its ConfigMap, its Deployment and its pod all agree with one
another. The default is read from the Supervisor Service file that vCenter has for the version
(the `KEY: VALUE` line of the settings file the Package carries). That is this run's file only if
this run added the version: vCenter keeps the file a version was first added with, so a later run
with another `--registry`, or with another build of the same version, installs that first file. If
vCenter does not give the file, or the file gives no such line, the setting is not held against
anything.

`--remove` decides by what it read, and deletes by what was agreed to. It reads what its question
says before it asks: whether the service is installed here and on another Supervisor, the plugin's
registration, the service in vCenter, and the users' toolbox pods. If one of those cannot be read,
it stops with nothing changed: what is not read is not known to be absent. Its question names the
Supervisor and vCenter, what it will do, and what that costs: every user's running toolbox work
and the files in their toolboxes, with how many toolbox pods there are now, and that the Supervisor
may delete the service's whole vSphere Namespace with anything else that is in it. A run that
finds nothing to remove asks nothing and deletes nothing: it only checks.

Once the service is uninstalled,
the Supervisor deletes the service's vSphere Namespace, with everything in it: it starts a while
after vCenter says that the service is gone, and takes a minute or more. What is in the vSphere
Namespace until then says nothing about what will be left, so `--remove` waits: a minute for the
deletion to start, and ten for it to end. Where the Supervisor keeps the vSphere Namespace, a sweep
of every type shows what is VKS Terminal's in it, and that is deleted, each object by its UID: a
delete that names the UID deletes the object that was read, and the Supervisor refuses it (HTTP
409) if another object has the name by then. Each object is asked for once; from then on it is only
read, until it is gone. A user's toolbox pod made while the remove runs goes too, as the question
says. Anything else that a second sweep finds was not read and not asked about: it is listed, for
the next run to ask about, and not deleted. `--remove` says "Removed" only when:

- no Supervisor has the service, and vCenter has neither the plugin nor (unless `--keep-service`)
  the service: each read by its ID or key, where only "not found" counts;
- the Supervisor no longer has the vSphere Namespace; or, where it keeps it (or does not say), a
  sweep of every type in it finds nothing of VKS Terminal's, and every type VKS Terminal makes
  could be listed.

Otherwise it lists what is left, and why, and exits 1; running it again picks up where it stopped.
A vSphere Namespace that the Supervisor is still deleting after the ten minutes is listed too.
It never deletes what is not VKS Terminal's: the Supervisor's own objects in the namespace, and
anything someone else put there, are shown and left alone. So are the Packages that vCenter makes
there for the service: the Supervisor does not let the vSphere administrator delete them, and they
go with the vSphere Namespace.

vCenter installs the service again only once it has finished with the vSphere Namespace the service
had before, which is some minutes after `--remove` has ended, and later than the Supervisor stops
showing it ("The namespace ... is in terminating status"). An install in that time waits, trying
again every 10 seconds, for ten minutes at most. A vCenter that was given the service only a moment
ago can also refuse to install it yet ("The service account is not ready. Please try again later."):
the install tries again every 10 seconds then too, for five minutes at most. And vCenter can report
a service it was just given in `ERROR` for a moment, before the Supervisor has taken it up: the
install waits a minute for that to pass, and fails only on an `ERROR` that stays.

Out of its reach, and so not checked: a Supervisor or cluster token a user copied out of their
toolbox before it was deleted (each lasts at most ten hours, and is otherwise only in the server's
memory and the pod's memory-backed volume, which go with them); vCenter's tasks and events, and
the Supervisor's audit log, which record what happened; and images that hosts or a registry
cached.

## More than one Supervisor

The plugin is one per vCenter (one extension key) and points at one server, so VKS Terminal for
vCenter runs on one Supervisor per vCenter. The installer refuses to install or register on a
Supervisor while another has the service. `--remove` removes it from one Supervisor at a time: while
another still has it, the plugin and the service in vCenter stay, and the run says so and exits 1.

Two ways to support several Supervisors, as stretch goals:

1. **One plugin per Supervisor.** Each Supervisor's server is registered under its own extension
   key (the key and the Supervisor's ID), with its own URL and pinned certificate, and shows as its
   own menu entry. Small change to the server, larger to the installer: `--status` and `--remove`
   would work per key, and an upgrade would have to find every one.
2. **One plugin that knows every Supervisor.** One server, on one Supervisor, signs users in to each
   Supervisor and routes each cluster's terminal to a toolbox pod on that cluster's Supervisor. One
   menu entry, but the server needs rights and a namespace on every Supervisor, and a sign-in per
   Supervisor; its failures would reach every Supervisor's users.

## Interfaces it depends on

Documented for plugins and automation:

- vCenter's ExtensionManager (`RegisterExtension`), with a `vsphere-client-remote` client: how the
  installer registers the page;
- the vSphere Client SDK (`htmlClientSdk.js`, loaded from vCenter, not bundled) and the session
  clone ticket (`/api/ui/vcenter/session/clone-ticket`, then `SessionManager.CloneSession`): how the
  server learns who the user is;
- vCenter's `GET /api/vcenter/namespaces-user/namespaces`: the user's vSphere Namespaces;
- vCenter's Supervisor Services API, including installing a service Broadcom did not sign
  (`accept_unverified_service`).

Not documented for clients other than VMware's own:

- the Supervisor's `/wcp/login`, which `kubectl vsphere login` uses: the sign-in to the Supervisor and,
  with a cluster's name in the body, to a VKS cluster;
- the Supervisor's `/wcp/workloads`, which lists the user's vSphere Namespaces, for users whom vCenter
  does not list them for.

Tested with vCenter 9.1.2 (VCF 9.1.2), VKS 3.8.1 and Kubernetes 1.36. A later release may change
the undocumented ones.

## Third-party software

The image's `/licenses/` holds this project's LICENSE and NOTICE and the licences of the
third-party software in it: Go's standard library and runtime (`go/`), each vendored Go module
(`golang.org/x/net/`), and the packages bundled in the page (`page/THIRD-PARTY.txt`, which the
server also serves next to the page). The server's `make test-image` fails if a module in
`vendor/modules.txt` has no licence there.

## Logs

The server logs requests (method, path, status, duration), sign-ins, terminal connections and
uploads (the file's path in the home folder, its size and how the upload ended) by user name. It never logs passwords, tokens, session tokens, tickets or what the terminal carries.
