# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0

"""A vCenter, a Supervisor and a plugin server on one port of this machine, for testing the
installer: just the calls it makes, with the state those change, and faults on demand. Every
name and secret in it is made up."""

import base64
import http.server
import io
import json
import pathlib
import re
import ssl
import subprocess
import threading
import time
import urllib.parse
import zipfile

SERVICE = "vks-terminal-vcenter.b-team-hq.github.io"
NAMESPACE = "svc-vks-terminal-vcenter-abcde"
INSTALLED = f"/api/vcenter/namespace-management/supervisors/sup-1/supervisor-services/{SERVICE}"
CATALOG = f"/api/vcenter/namespace-management/supervisor-services/{SERVICE}"
OBJECTS = f"/api/v1/namespaces/{NAMESPACE}"


def make_certificate(folder: pathlib.Path) -> None:
    """A CA (ca.pem), and a certificate it signs for 127.0.0.1 and vcenter.test (server.pem, server.key)."""

    def openssl(*args):
        subprocess.run(["openssl", *args], cwd=folder, check=True, capture_output=True)

    (folder / "openssl.cnf").write_text(
        "[req]\ndistinguished_name=dn\nprompt=no\n[dn]\nCN=VKS Terminal installer test\n"
        "[ca]\nbasicConstraints=critical,CA:TRUE\nkeyUsage=critical,keyCertSign,cRLSign\n"
        "subjectKeyIdentifier=hash\n"
        "[server]\nbasicConstraints=CA:FALSE\nsubjectAltName=IP:127.0.0.1,DNS:vcenter.test\n"
        "extendedKeyUsage=serverAuth\nauthorityKeyIdentifier=keyid\n"
    )
    config = ["-config", "openssl.cnf"]
    openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2", "-subj", "/CN=Test CA",
            "-extensions", "ca", *config, "-keyout", "ca.key", "-out", "ca.pem")
    openssl("req", "-newkey", "rsa:2048", "-nodes", "-subj", "/CN=127.0.0.1", *config,
            "-keyout", "server.key", "-out", "server.csr")
    openssl("x509", "-req", "-in", "server.csr", "-CA", "ca.pem", "-CAkey", "ca.key", "-set_serial", "1",
            "-days", "2", "-extfile", "openssl.cnf", "-extensions", "server", "-out", "server.pem")


class FakeVCenter:
    """State: `installed` is the service on the Supervisor (None if it is not there), `objects` the
    names of the pods, Secrets and ConfigMaps in its vSphere Namespace, `packages` what vCenter made
    there for the service, which only vCenter deletes.

    Once the service is uninstalled, the Supervisor deletes its vSphere Namespace with everything in
    it, as a real one does, unless `keeps_namespace`: the vSphere Namespace is there as before for
    `lingers` looks at it, then being deleted for `goes` looks, then gone; and vCenter refuses to
    install the service again until then, and `lags` times more. A look is a read of the vSphere
    Namespace itself, or a try to install: nothing here takes time.

    Faults: `faults` holds (method, path pattern, codes): each matching call takes the next code
    from the list, where None is the normal answer and (code, message) a refusal that says why;
    the last code repeats. `stuck` holds objects
    that a DELETE does not remove. `slow` holds (method, path pattern, seconds): a matching call
    is answered that much later."""

    def __init__(self, folder: pathlib.Path):
        self.folder = folder
        self.reset()
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(folder / "server.pem", folder / "server.key")
        fake = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def handle_any(self):
                length = int(self.headers.get("Content-Length") or 0)
                body = self.rfile.read(length)
                if self.command == "POST" and self.path == "/api/session":
                    fake.signed_in = base64.b64decode(self.headers.get("Authorization", "")[len("Basic "):]).decode()
                with fake.lock:
                    code, answer, headers = fake.answer(self.command, urllib.parse.unquote(self.path), body)
                # A slow call takes effect when it arrives; it is its answer that is late.
                time.sleep(fake.delay(self.command, urllib.parse.unquote(self.path).partition("?")[0]))
                data = answer if isinstance(answer, bytes) else b"" if answer is None else json.dumps(answer).encode()
                self.send_response(code)
                for name, value in headers.items():
                    self.send_header(name, value)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            do_GET = do_POST = do_PUT = do_PATCH = do_DELETE = handle_any

            def log_message(self, *args):
                pass

        class Server(http.server.ThreadingHTTPServer):
            # The installer looks at the certificate first, and drops that connection.
            def handle_error(self, request, client_address):
                pass

        self.server = Server(("127.0.0.1", 0), Handler)
        self.server.socket = context.wrap_socket(self.server.socket, server_side=True)
        self.address = f"127.0.0.1:{self.server.server_address[1]}"
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def reset(self):
        self.lock = threading.Lock()
        self.installed = None
        self.config = ""  # yaml_service_config, as vCenter returns it
        self.versions = []
        self.registered = False
        self.extension = {}  # the plugin's registration, as the installer sent it last
        self.registration_stale = False  # vCenter takes a registration, and keeps the one it had
        self.unmade = set()  # objects the package should make, and does not
        self.unregister_ignored = False  # UnregisterExtension answers, but the plugin stays
        self.objects = set()
        self.others = set()  # objects in the vSphere Namespace that are not VKS Terminal's
        self.packages = set()  # vCenter's own objects for the service in the vSphere Namespace
        self.namespace = False
        self.keeps_namespace = False
        self.lingers, self.goes, self.lags = 2, 3, 2
        self.ending = None  # what the next looks at a vSphere Namespace that is on its way out find
        self.refusals = 0  # installs vCenter still refuses, with the vSphere Namespace gone
        self.supervisors = {"sup-1": "test"}
        self.elsewhere = set()  # other Supervisors (IDs) that have the service installed
        self.faults = []
        self.stuck = set()
        self.slow = []
        self.changes = []  # every call that changes something, but signing in and out
        self.sessions = []  # every call that signs in or out
        self.signed_in = ""  # the user and password of the last sign-in, as user:password
        self.package = ""  # the Supervisor Service file added last

    def install(self, config, version="0.4.0"):
        """The service as an earlier run left it; config is its settings' text, or base64 (bytes)."""
        self.installed = version
        self.config = config.decode() if isinstance(config, bytes) else base64.b64encode(config.encode()).decode()
        self.versions = [version]
        self.registered = True
        self.running()

    def running(self):
        self.namespace, self.ending, self.refusals = True, None, 0
        made = PACKAGE_OBJECTS - {SERVER_POD} if UPGRADE_OBJECTS <= self.objects else PACKAGE_OBJECTS
        self.objects |= (made | {"secrets/vks-terminal-vcenter-tls", "configmaps/vks-terminal-vcenter-certificate"}) - self.unmade
        self.packages = {f"packages.data.packaging.carvel.dev/{SERVICE}.{v}" for v in self.versions}
        # Every vSphere Namespace shows the Supervisor's own packages too.
        self.others |= {"serviceaccounts/default", "configmaps/kube-root-ca.crt",
                        "packages.data.packaging.carvel.dev/someone-elses.example.com.1.2.3"}

    def look(self):
        """What a look at the vSphere Namespace finds: "there", "going" or "gone"."""
        if not self.namespace:
            return "gone"
        if self.ending is None:
            return "there"
        if self.ending:
            return self.ending.pop(0)
        self.namespace, self.ending, self.refusals = False, None, self.lags
        self.objects, self.others, self.packages = set(), set(), set()
        return "gone"

    def second_supervisor(self, installed=True):
        """A second Supervisor, `other`, which has the service too if installed."""
        self.supervisors["sup-2"] = "other"
        if installed:
            self.elsewhere.add("sup-2")

    def sent_settings(self):
        """The settings the installer gave the service last."""
        return json.loads(base64.b64decode(self.config))

    def delay(self, method, path):
        return max([seconds for m, pattern, seconds in self.slow if m == method and re.fullmatch(pattern, path)], default=0)

    def fault(self, method, path):
        for fault in self.faults:
            if fault[0] == method and re.fullmatch(fault[1], path):
                codes = fault[2]
                return codes.pop(0) if len(codes) > 1 else codes[0]
        return None

    def answer(self, method, target, body):
        path, _, query = target.partition("?")
        session = "/session" in path.lower() or path == "/wcp/login"
        if session:
            self.sessions.append(f"{method} {path}")
        if method != "GET" and not session and not path.endswith("/FindExtension"):
            self.changes.append(f"{method} {path}" + (f"?{query}" if query else ""))
        code = self.fault(method, path)
        if isinstance(code, tuple):
            return code[0], {"message": code[1]}, {}
        if code:
            return code, {"message": f"made-up refusal {code}"}, {}
        if path.startswith(("/api/v1/", "/apis")) or path == "/api/v1":
            return self.supervisor(method, path, query)
        route = getattr(self, "route_" + method.lower())(path, body)
        return route if len(route) == 3 else (*route, {})

    # --- vCenter ---

    def route_get(self, path, _):
        ca = (self.folder / "ca.pem").read_text()
        fixed = {
            "/": {},
            "/sdk/vimServiceVersions.xml": b"<namespaces><version>9.1.0.0</version></namespaces>",
            "/plugin.json": {"manifestVersion": "1.0.0"},
            "/api/vcenter/namespace-management/supervisors/summaries": {
                "items": [{"supervisor": i, "info": {"name": n, "APIEndpoint": self.address}} for i, n in self.supervisors.items()]
            },
            "/api/vcenter/certificate-management/vcenter/trusted-root-chains": [{"chain": "one"}],
            "/api/vcenter/certificate-management/vcenter/trusted-root-chains/one": {"cert_chain": {"cert_chain": [ca]}},
        }
        if path in fixed:
            return 200, fixed[path]
        if path == "/certs/download.zip":
            # vCenter's CA list, as it gives it: each CA for Linux, macOS and Windows, with its CRL.
            other = (self.folder / "server.pem").read_text()
            archive = io.BytesIO()
            with zipfile.ZipFile(archive, "w") as z:
                for name, text in (("certs/lin/0a1b2c3d.0", other), ("certs/lin/4e5f6a7b.0", ca), ("certs/lin/4e5f6a7b.r0", "a CRL"),
                                   ("certs/mac/4e5f6a7b.0", ca), ("certs/win/4e5f6a7b.0.crt", ca)):
                    z.writestr(name, text)
            return 200, archive.getvalue()
        if path == INSTALLED and self.installed:
            return 200, {"config_status": "CONFIGURED", "current_version": self.installed, "yaml_service_config": self.config}
        if path == INSTALLED.replace("sup-1", "sup-2") and "sup-2" in self.elsewhere:
            return 200, {"config_status": "CONFIGURED", "current_version": "0.4.0", "yaml_service_config": ""}
        if path == CATALOG and self.versions:
            return 200, {"state": "ACTIVATED"}
        if path == CATALOG + "/versions" and self.versions:
            return 200, [{"version": v} for v in self.versions]
        if path.startswith(CATALOG + "/versions/") and path.rsplit("/", 1)[1] in self.versions:
            return 200, {}
        return 404, {"error_type": "NOT_FOUND"}

    def route_post(self, path, body):
        if path == "/api/session":
            return 201, "test-session"
        if path == "/wcp/login":
            return 200, {"session_id": "test-token"}
        call = path.rsplit("/", 1)[1]
        if path.startswith("/sdk/vim25/"):
            if call == "FindExtension":
                if not self.registered:
                    return 200, None
                # One that an earlier run left is of the version the fake starts with.
                return 200, self.extension or {"version": "0.4.0", "client": [{"url": f"https://{self.address}/plugin.json"}]}
            if call in ("RegisterExtension", "UpdateExtension"):
                self.registered = True
                if not self.registration_stale:
                    self.extension = {key: value for key, value in json.loads(body)["extension"].items() if key in ("version", "client")}
            if call == "UnregisterExtension" and not self.unregister_ignored:
                self.registered = False
            return 200, None, {"vmware-api-session-id": "test-vim-session"} if call == "Login" else {}
        if path in ("/api/vcenter/namespace-management/supervisor-services", CATALOG + "/versions"):
            spec = json.loads(body)["carvel_spec"]
            content = self.package = base64.b64decode(spec.get("version_spec", spec)["content"]).decode()
            self.versions.append(re.search(r"^  version: (\S+)", content, re.M)[1].strip("\"'"))
            return 201, None
        if path == INSTALLED.rsplit("/", 1)[0]:
            # vCenter installs the service again only once it has finished with the vSphere Namespace
            # the service had before, which is later than the Supervisor stops showing it.
            self.look()
            if self.ending is not None or self.refusals > 0:
                self.refusals = max(self.refusals - 1, 0)
                why = (f"The namespace ({NAMESPACE}) is in terminating status. Please wait for the namespace to be "
                       "fully deleted before attempting to install the service again.")
                version = json.loads(body)["version"]
                return 400, {"messages": [{
                    "args": [SERVICE, version, "sup-1", why],
                    "default_message": f"Failed to create Supervisor Service ({SERVICE}) version ({version}) on cluster (sup-1): {why}",
                }]}
            return self.route_put(path, body)
        return 404, None

    def route_put(self, _, body):
        request = json.loads(body)
        if self.installed and self.installed != request["version"]:
            # An upgrade: a new ReplicaSet, and its pod in place of the old one.
            self.objects -= {SERVER_POD}
            self.objects |= UPGRADE_OBJECTS - self.unmade
        self.installed, self.config = request["version"], request["yaml_service_config"]
        self.running()
        return 204, None

    def route_patch(self, _path, _body):
        return 204, None

    def route_delete(self, path, _):
        if path == INSTALLED:
            self.installed = None
            self.objects -= PACKAGE_OBJECTS | UPGRADE_OBJECTS
            if not self.keeps_namespace:
                self.ending = ["there"] * self.lingers + ["going"] * self.goes
        elif path == INSTALLED.replace("sup-1", "sup-2"):
            self.elsewhere.discard("sup-2")
        elif path == CATALOG:
            self.versions = []
        elif path.startswith(CATALOG + "/versions/"):
            self.versions.remove(path.rsplit("/", 1)[1])
        return 204, None

    # --- The Supervisor's Kubernetes API ---

    def supervisor(self, method, path, query):
        def answer(code, body):
            return code, body, {}

        if method == "GET" and path == "/apis":
            return answer(200, {"groups": [{"preferredVersion": {"groupVersion": gv}} for gv in GROUPS if gv != "v1"]})
        if method == "GET" and path.removeprefix("/api/").removeprefix("/apis/") in GROUPS:
            gv = path.removeprefix("/api/").removeprefix("/apis/")
            return answer(200, {"resources": [{"name": r, "namespaced": n, "verbs": ["get", "list", "delete"]}
                                              for r, n in GROUPS[gv]]})
        if method == "GET" and path in ("/api/v1/namespaces", OBJECTS):
            state = self.look()
            going = {"deletionTimestamp": "2026-01-02T03:04:05Z"} if state == "going" else {}
            namespace = {"metadata": {"name": NAMESPACE, **going}, "status": {"phase": "Terminating" if going else "Active"}}
        if path == "/api/v1/namespaces":
            assert query == "labelSelector=appplatform.vmware.com/serviceId=vks-terminal-vcenter", query
            return answer(200, {"items": [] if state == "gone" else [namespace]})
        if method == "GET" and path == OBJECTS:
            return answer(200, namespace) if state != "gone" else answer(404, {"message": f'namespaces "{NAMESPACE}" not found'})
        match = re.fullmatch(r"/(?:api/(v1)|apis/([^/]+)/([^/]+))/namespaces/" + NAMESPACE + r"/([a-z]+)(?:/([a-z0-9.+-]+))?", path)
        if not match:
            return answer(500, {"message": f"a call the installer must not make: {method} {path}"})
        core, group, version, resource, name = match.groups()
        gv = "v1" if core else f"{group}/{version}"
        if (resource, True) not in GROUPS.get(gv, []):
            return answer(404, {"message": f"no type {resource} in {gv}"})
        kind = resource + ("" if core else "." + group)
        everything = self.objects | self.others | self.packages
        if name is None:
            if method != "GET":
                return answer(500, {"message": f"a call the installer must not make: {method} {path}"})
            names = sorted(o.split("/", 1)[1] for o in everything if o.split("/", 1)[0] == kind) if self.namespace else []
            items = [{"metadata": {"name": n, "labels": labels(kind, n)}} for n in names]
            if query:
                assert kind == "pods" and query == "labelSelector=app.kubernetes.io/name=vks-terminal-vcenter-toolbox", query
                items = [i for i in items if i["metadata"]["labels"].get("app.kubernetes.io/name") == "vks-terminal-vcenter-toolbox"]
            return answer(200, {"items": items})
        obj = f"{kind}/{name}"
        if obj == "services/vks-terminal-vcenter" and self.installed and method == "GET":
            return answer(200, {"status": {"loadBalancer": {"ingress": [{"ip": self.address}]}}})
        if obj not in everything:
            return answer(404, {"message": f"{obj} not found"})
        if method == "DELETE" and obj in self.packages:
            return answer(403, {"message": f'{kind} "{name}" is forbidden: User "sso:Administrator@vsphere.local" cannot delete '
                                           f'resource "{resource}" in API group "{group}" in the namespace "{NAMESPACE}"'})
        if method == "DELETE":
            assert obj in self.objects, f"the installer deleted {obj}, which is not VKS Terminal's"
            if obj not in self.stuck:
                self.objects.discard(obj)
            return answer(200, {})
        return answer(200, {"data": {"tls.crt": (self.folder / "server.pem").read_text()}})


# The API's types: (resource, namespaced), by group version.
GROUPS = {
    "v1": [("pods", True), ("pods/log", True), ("secrets", True), ("configmaps", True), ("services", True),
           ("serviceaccounts", True), ("endpoints", True), ("events", True), ("namespaces", False)],
    "apps/v1": [("deployments", True), ("replicasets", True)],
    "rbac.authorization.k8s.io/v1": [("roles", True), ("rolebindings", True), ("clusterroles", False)],
    "discovery.k8s.io/v1": [("endpointslices", True)],
    "events.k8s.io/v1": [("events", True)],
    "data.packaging.carvel.dev/v1alpha1": [("packages", True), ("packagemetadatas", True)],
    "example.vmware.com/v1": [("widgets", True)],
}

# What the service's package makes, which uninstalling it removes; and what an upgrade adds.
SERVER_POD = "pods/vks-terminal-vcenter-5d8f7-x2x9q"
UPGRADE_OBJECTS = {"replicasets.apps/vks-terminal-vcenter-7c9d1", "pods/vks-terminal-vcenter-7c9d1-k4m2p"}
PACKAGE_OBJECTS = {
    "deployments.apps/vks-terminal-vcenter", "replicasets.apps/vks-terminal-vcenter-5d8f7",
    SERVER_POD, "services/vks-terminal-vcenter", "endpoints/vks-terminal-vcenter",
    "endpointslices.discovery.k8s.io/vks-terminal-vcenter-abc12", "serviceaccounts/vks-terminal-vcenter",
    "roles.rbac.authorization.k8s.io/vks-terminal-vcenter", "rolebindings.rbac.authorization.k8s.io/vks-terminal-vcenter",
    "configmaps/vks-terminal-vcenter-settings",
}


def labels(kind, name):
    """The labels an object has: toolbox pods are known by theirs only."""
    if kind == "pods" and name.startswith("toolbox-"):
        return {"app.kubernetes.io/name": "vks-terminal-vcenter-toolbox", "app.kubernetes.io/part-of": "vks-terminal-vcenter"}
    if name.startswith("labelled-"):
        return {"app.kubernetes.io/part-of": "vks-terminal-vcenter"}
    return {}
