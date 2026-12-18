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
  [VKS Terminal](https://github.com/b-team-hq/vks-terminal-vcfa) toolbox image, in the service's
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
   with the user's name from vCenter, then clears the request body and the decoded password. It
   never logs or stores the password. Clearing is best effort: Go's TLS and HTTP code hold their
   own copies in buffers the server does not control, until the memory is reused.
3. The Supervisor returns a JWT for the user, valid ten hours. The server checks its subject is the
   vCenter user, and keeps it **in memory only**, keyed by user.
4. For each VKS cluster, the server exchanges that token at `/wcp/login` for a token of the
   cluster (the Supervisor accepts its own token as a bearer there), again in memory.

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
or a job that nobody types into ends with a sign-out, and the job with the pod.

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
the pod is gone or the user has signed in again (their pod is then theirs). A pod still being
deleted five minutes after it was asked to is logged on each pass ("could not remove the toolbox pod
of ..."), so the server's log shows what is outstanding. A pod whose host never answers again keeps
any tokens it was not wiped of until they expire or the pod is gone.

## Direct sign-in, for the users of vSphere Namespaces

Off unless `directAddress` is set. A user with only a role in a vSphere Namespace holds no vCenter
privilege, so the vSphere Client shows them no plugin and vCenter cannot vouch for them. With the
setting, the server also serves the page at its own address, `https://<directAddress>/`, and the
Supervisor says who the user is instead:

```text
browser ──▶ server :443 (its own address) ──▶ Supervisor /wcp/login (who is this? and their token)
                  │                       └──▶ Supervisor Kubernetes API, as the user (may they list clusters?)
                  └──▶ Supervisor Kubernetes API ──▶ toolbox pod (exec)
```

1. The page, opened outside the vSphere Client, finds no vSphere Client SDK and asks the server
   (`POST /api/session`, with no session). The server answers `direct`, and the page shows a form
   for a user name and a password. Without the setting the server answers as before, and the page
   says to open it from the vSphere Client.
2. `POST /api/direct/signin` takes both. The server refuses a name with a colon or a control
   character (the Supervisor reads the name and password as one `name:password` text), sends them
   to `/wcp/login`, and clears the password as in the sign-in above. **The user is the subject of
   the token the Supervisor returns**, never the name that was typed.
3. The Supervisor signs in every SSO user, so the server then checks the user has a vSphere
   Namespace: with the user's own token, it lists the vSphere Namespaces the Supervisor gives for
   them (`/wcp/workloads`) and asks for the clusters of each
   (`GET /apis/cluster.x-k8s.io/v1beta1/namespaces/<name>/clusters?limit=1`). One that answers is
   enough. None: 403, and nothing is kept. An answer that cannot be read is neither: 502.
4. The server keeps the token as for any signed-in user and answers with a **session**: 32 random
   bytes, which the page keeps in memory only and sends in the `X-VKS-Terminal-Session` header on
   every later call. No cookie, and nothing in the browser's storage: a reload asks for the
   password again, and returns to the same shell. A user has at most 8 sessions (the oldest ends),
   and at most 50 users are signed in this way at once.
5. Every minute the server asks again, for every vSphere Namespace each such user had. A 403 where
   there was a 200 signs the user out as **Sign out and delete toolbox** does: their terminals end
   with the reason, their sessions end, and their pod is deleted. An answer that cannot be read
   signs nobody out. Signing out, the idle time and expiry work as for the vSphere Client's users.

From there on nothing differs: the same toolbox pod, in the service's vSphere Namespace, with the
user's own tokens. The vSphere Client's way in is unchanged, and a call with an `X-VC-Session`
header is always answered by it.

**The link.** So that a user finds the address where they already are, the server
([`internal/signpost`](../server/internal/signpost/signpost.go)) keeps a Deployment named
`open-vks-terminal` in every vSphere Namespace of the Supervisor (a namespace with the label
`vSphereClusterID`, that is not a Supervisor Service's): no replicas, so no pod ever runs, and the
annotation `vks-terminal-vcenter.b-team-hq.github.io/open` with the address. The Local Consumption
Interface lists Deployments and shows an address in their YAML as a link. The server puts the links
right at start and every five minutes.

Two ValidatingAdmissionPolicies in the package make the name worth trusting:

- `vks-terminal-vcenter-signpost`: in a vSphere Namespace, only the server's service account
  creates or changes a Deployment named `open-vks-terminal`, or its scale. Kubernetes' own
  controllers are let through; deleting it is left to whoever may delete Deployments, and the
  server puts it back.
- `vks-terminal-vcenter-signpost-publisher`: the server's service account creates and changes no
  Deployment but that one, with no replicas and with exactly this address. Kubernetes cannot limit
  a create by name, so its ClusterRole allows creating any Deployment; this policy takes that back.

Each link is owned by the first policy (an owner reference), so Kubernetes deletes the links when
the policy goes, with the service or when the setting is emptied: no link outlasts what protects
it, and the server places none while it cannot read that policy. A Deployment of that name that was
there before and has no replicas is replaced; one with replicas is someone's workload, and is left
alone and reported in the server's log.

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
([what it does](https://github.com/b-team-hq/vks-terminal-vcfa/blob/main/docs/toolbox.md#vks-terminal-kubeconfig)).
It holds kubectl's lock on the kubeconfig meanwhile, so a `kubectl config` command the user runs
during a setup either fails (`file exists`) or is kept; it never writes the old contexts back over the
new ones. kubectx and kubens take no lock, so it reads the old kubeconfig again if they changed it. A
toolbox image from before that program (the default one still is, and a `--toolbox-image` can be),
or one whose program has no `replace` (exit status 2), works as before: the script then does it
itself, with kubectl, without the lock. If the program is there and fails, the setup fails and the
old kubeconfig stays. Neither reads the user's kuberc, whose defaults could hide contexts. CI runs the
script's tests both ways, with the program built from the vks-terminal-vcfa commit that
`.github/workflows/ci.yml` names.

Only an answer takes a context away: a vSphere Namespace the Supervisor no longer lists, or one
whose clusters the user may not list (403) or that has none (404). What cannot be read this time (an
error or a timeout, listing the vSphere Namespaces, a vSphere Namespace's clusters or a cluster's
token) is not taken to be gone: its contexts, and the tokens the pod has for them, are kept. The
page shows a warning for as long as the connection is open, and the next connection tries again
rather than standing by the incomplete setup for ten minutes.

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
   server (`progress`, `notice`, `open`, `exit`, `ping`); the page keeps a `notice` (a warning) on
show while the connection is open. Both sides send a keepalive every 30 seconds.

A vSphere Pod cannot resize a connected exec, so the page reconnects at the new size when its frame
changes size, back to the same shell.

What is typed or pasted while the terminal is not connected (opening, reconnecting, closed) is
dropped, never kept for later, and the status line says so. For half a second after the shell is
back, input is still dropped: the pod's terminal holds keys until the shell has attached, and would
otherwise give the shell the end of a word whose start was dropped.

## Uploads

**Upload files**, or files dropped on the terminal, go through the server to
`vks-terminal-files put` in the user's pod (the toolbox image's, from VKS Terminal's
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

With `directAddress` set, the package adds a ClusterRole and its binding for the links, and the two
policies above:

| Resource | Verbs | Why |
| --- | --- | --- |
| namespaces | list | which namespaces are vSphere Namespaces |
| deployments (apps) | create; get, update, delete on `open-vks-terminal` | the link; the publisher policy limits create to that name |
| validatingadmissionpolicies | get on `vks-terminal-vcenter-signpost` | its UID, which owns the links |

It reads no workload, Secret or ConfigMap of any vSphere Namespace, and the access checks of direct
sign-in are made as the user, not with these rights.

## Certificates

The server generates a self-signed RSA-3072 certificate on first start, keeps it in the Secret
`vks-terminal-vcenter-tls`, and publishes the certificate (not the key) in the ConfigMap
`vks-terminal-vcenter-certificate`. The installer reads that ConfigMap through the
Supervisor's API, connects to the server pinning that certificate's key, and registers the plugin
with the certificate, which vCenter then pins for every proxied request. It finds the service's
vSphere Namespace in vCenter's record of the installed service, and checks the Supervisor labels
that namespace with the service's ID (`appplatform.vmware.com/serviceId`).

The server verifies vCenter and the Supervisor's API endpoint with vCenter's trusted root
certificates, which the installer reads from vCenter and puts in the settings.

## Settings

The installer writes the service's settings; the Supervisor passes them to the package.

| Setting | Default | What |
| --- | --- | --- |
| `vcenter.host` | `--vcenter` | vCenter's name, as its certificate gives it |
| `vcenter.address` | none | where to reach vCenter, if the Supervisor cannot resolve its name (`--vcenter-address`) |
| `vcenter.caBundle` | vCenter's trusted roots | verifies vCenter and the Supervisor's API endpoint |
| `supervisor.endpoint` | the Supervisor's API endpoint | where to sign users in |
| `requiredPrivilege` | `Namespaces.Manage` | the privilege a user needs on the root folder (`--privilege`) |
| `toolboxImage` | VKS Terminal's toolbox for Kubernetes 1.36, by digest | the toolbox pods' image (`--toolbox-image`) |
| `idleSignOutMinutes` | 60 | minutes without opening a terminal or typing in one before a user is signed out; 0 never (`--idle-sign-out`) |
| `directAddress` | none | the name or address, with a port if not 443, at which the users of vSphere Namespaces open the terminal and sign in to the Supervisor themselves; none leaves the terminal to the vSphere Client (`--direct-address`) |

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

With `directAddress` set there is a third place, which **`--status` and `--remove` do not read
yet**: the ClusterRole, ClusterRoleBinding and the two policies with their bindings (all named
`vks-terminal-vcenter-signpost…`, made by the Supervisor from the package and deleted by it when the
service is uninstalled), and the links (a Deployment `open-vks-terminal` in each vSphere Namespace,
made by the server and deleted by Kubernetes with the policy that owns them).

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
- vCenter's Supervisor Services API, including installing a service Broadcom did not sign
  (`accept_unverified_service`).

Not documented for clients other than VMware's own:

- the Supervisor's `/wcp/login`, which `kubectl vsphere login` uses: the sign-in, and the exchange
  of the Supervisor token for a VKS cluster's (the Supervisor token as a bearer, with the cluster's
  name in the body);
- the Supervisor's `/wcp/workloads`, which lists the user's vSphere Namespaces.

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
A direct sign-in is logged by the name the Supervisor gave, with how many vSphere Namespaces the
user has; one that is refused is logged without the name that was typed, which may be a password
typed into the wrong field. The links are logged when their count changes.
