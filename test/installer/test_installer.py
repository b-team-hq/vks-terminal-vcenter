# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0

"""Runs the installers, whole, against a fake vCenter on this machine (fake_vcenter.py), and
expects the same of each: the bash and PowerShell scripts, and the Go installer that replaces
them, as "go". Python 3.9 or later and openssl; no packages.

    python3 test/installer/test_installer.py             every shell found here
    SHELLS=bash,pwsh python3 test/installer/test_installer.py -v    these, or fail
    SHELLS=go INSTALL_VKS_TERMINAL=installer/dist/test/install-vks-terminal_Linux_x86_64 \\
        python3 test/installer/test_installer.py         the Go one: a build of make -C installer build
"""

import hashlib
import json
import os
import pathlib
import shutil
import signal
import ssl
import subprocess
import sys
import tempfile
import time
import unittest

from fake_vcenter import CATALOG, INSTALLED, NAMESPACE, OBJECTS, FakeVCenter, make_certificate

REPO = pathlib.Path(__file__).resolve().parents[2]
DIGEST = "@sha256:" + "a" * 64
DEFAULT_DIGEST = "@sha256:" + "d" * 64
DEFAULT_IMAGE = "ghcr.io/b-team-hq/vks-terminal/vks-terminal" + DEFAULT_DIGEST
PACKAGE = f"""kind: PackageMetadata
spec:
  displayName: VKS Terminal for vCenter
---
kind: Package
spec:
  version: 0.5.0
  template:
    image: ghcr.io/b-team-hq/vks-terminal-vcenter/vks-terminal-vcenter{DIGEST}
    values: |
      requiredPrivilege: Namespaces.Manage
      idleSignOutMinutes: 60
      toolboxImage: {DEFAULT_IMAGE}
"""
# vcenter as some YAML writers give it.
FLOW = r"""vcenter: {address: 192.0.2.3, caBundle: "-----BEGIN CERTIFICATE-----\n, address: no,\
    \ }-----END CERTIFICATE-----", host: 'vc.example.com'}
"""
# The Go installer to test, as "go": a build whose waits take no time (make -C installer test).
GO = os.environ.get("INSTALL_VKS_TERMINAL", "")
GO = os.path.abspath(GO) if GO else ""
# The shells to test: those that $SHELLS names, or all that are here.
SHELLS = [s for s in os.environ.get("SHELLS", "").split(",") if s]
if not SHELLS:
    SHELLS = [s for s in ("bash", "pwsh", "powershell") if shutil.which(s) and (os.name != "nt" or s != "bash")]
    SHELLS += ["go"] if GO else []


def settings(**more):
    """The settings the installers record, as JSON."""
    base = {"vcenter": {"host": "vc.example.com", "address": "", "caBundle": "x"}, "supervisor": {"endpoint": "192.0.2.1"}}
    base["vcenter"].update(more.pop("vcenter", {}))
    return json.dumps({**base, **more})


class Installer:
    """The tests, which run in each shell (below)."""

    shell = ""

    @classmethod
    def setUpClass(cls):
        cls.folder = pathlib.Path(tempfile.mkdtemp())
        cls.addClassCleanup(shutil.rmtree, cls.folder, True)
        make_certificate(cls.folder)
        cls.fake = FakeVCenter(cls.folder)
        (cls.folder / "supervisor-service.yaml").write_text(PACKAGE)
        # The waits between tries take no time here.
        (cls.folder / "bin").mkdir()
        (cls.folder / "bin" / "sleep").write_text("#!/bin/sh\n")
        (cls.folder / "bin" / "sleep").chmod(0o755)

    def command(self, mode, *flags, yes=True, password="made-up", **options):
        """The command line that runs the installer in self.shell, and its environment. flags and
        options are in bash's spelling, without dashes; an option that is None is left out."""
        shell = self.shell
        options = {"vcenter": self.fake.address, "user": "administrator@vsphere.local",
                   "ca": str(self.folder / "ca.pem"), **options}
        if mode == "install":
            options.setdefault("files", str(self.folder))
        options = {name: value for name, value in options.items() if value is not None}
        flags = (*(["yes"] if yes else []), *flags)
        # The installers talk to this machine only, whatever proxy the tests are run behind.
        env = dict(os.environ)
        for name in ("NO_PROXY", "no_proxy"):
            env[name] = ",".join(filter(None, [env.get(name), "127.0.0.1,localhost,vcenter.test"]))
        env.pop("VSPHERE_USER", None)
        env.pop("VSPHERE_PASSWORD", None)
        if password is not None:
            env["VSPHERE_PASSWORD"] = password
        if shell in ("bash", "go"):
            env["PATH"] = f"{self.folder / 'bin'}{os.pathsep}{env['PATH']}"
            program = ["bash", str(REPO / "install-vks-terminal")] if shell == "bash" else [GO]
            args = [*program, f"--{mode}", *(f"--{f.replace('_', '-')}" for f in flags)]
            for name, value in options.items():
                args += [f"--{name.replace('_', '-')}", value]
        else:
            def spell(name):
                return "-" + {"vcenter": "VCenter", "vcenter_address": "VCenterAddress"}.get(
                    name, "".join(w.capitalize() for w in name.replace("-", "_").split("_")))

            quoted = " ".join([spell(mode), *map(spell, flags)] + [f"{spell(n)} '{v}'" for n, v in options.items()])
            args = [shell, "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command",
                    f"function global:Start-Sleep {{}}; & '{REPO / 'install-vks-terminal.ps1'}' {quoted}; exit $LASTEXITCODE"]
        return args, env

    def run_installer(self, mode, *flags, terminal=None, **options):
        """Runs the installer in self.shell: its exit code and what it said. terminal=False runs it
        where there is no terminal to ask on, for certain; otherwise it has the tests' own, if any."""
        args, env = self.command(mode, *flags, **options)
        apart = {}
        if terminal is False:
            apart = {"creationflags": 0x00000008} if os.name == "nt" else {"start_new_session": True}  # DETACHED_PROCESS
        run = subprocess.run(args, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                             stderr=subprocess.STDOUT, timeout=300, **apart)
        # PowerShell may wrap a long error: compare without line breaks.
        return run.returncode, " ".join(run.stdout.decode("utf-8", "replace").split())

    def run_on_terminal(self, answers, mode, *flags, **options):
        """Runs the installer on a terminal of its own, with nothing on its standard input, and
        types each of answers, (question, answer), once its question shows (on_terminal.py). Its
        exit code, and everything the terminal showed: what the installer said, and what was typed
        if it echoed."""
        args, env = self.command(mode, *flags, **options)
        # bash asks, and only then stops the terminal's echo: the answer waits for that.
        pause = "0.5" if self.shell == "bash" else "0"
        run = subprocess.run([sys.executable, str(pathlib.Path(__file__).with_name("on_terminal.py")), json.dumps(answers), pause, *args],
                             env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=300)
        return run.returncode, " ".join(run.stdout.decode("utf-8", "replace").split())

    def needs(self, *shells, posix=False):
        """Skips a test of what only some installers do, or do only on Linux and macOS."""
        if self.shell not in shells or (posix and os.name != "posix"):
            self.skipTest(f"not for {self.shell} on {os.name}")

    def setUp(self):
        self.fake.reset()

    def assertRun(self, result, code, *said):
        self.assertEqual(result[0], code, result[1])
        for text in said:
            self.assertIn(text, result[1])

    # --- Install ---

    def test_first_install(self):
        self.assertRun(self.run_installer("install"), 0, "registered: reload the vSphere Client")
        self.assertEqual(self.fake.installed, "0.5.0")
        sent = self.fake.sent_settings()
        self.assertNotIn("toolboxImage", sent)
        self.assertIn("BEGIN CERTIFICATE", sent["vcenter"]["caBundle"])

    # --- Upgrade: the installed service's settings (V06) ---

    def upgrade(self, config, *flags, **options):
        self.fake.install(config)
        result = self.run_installer("install", *flags, **options)
        return result, self.fake.sent_settings() if result[0] == 0 else None

    def test_upgrade_keeps_settings(self):
        image = "mirror.example.com:5443/team/other" + DIGEST
        yaml = (
            "---\n# recorded by vCenter\nvcenter:\n  host: vc.example.com\n  address: 192.0.2.3  # site\n"
            "  caBundle: |\n    -----BEGIN CERTIFICATE-----\n    address: not this\n    -----END CERTIFICATE-----\n"
            "supervisor:\n  endpoint: 192.0.2.1\n  address: nor this\nrequiredPrivilege: 'Demo.Use' # site\n"
            f'idleSignOutMinutes: 0 # never\ntoolboxImage: "{image}"\nnamespace: {NAMESPACE}\n'
        )
        configs = {
            "JSON": settings(vcenter={"address": "192.0.2.3"}, requiredPrivilege="Demo.Use", idleSignOutMinutes=0, toolboxImage=image),
            "YAML": yaml,
            "YAML, CRLF": yaml.replace("\n", "\r\n"),
            "YAML with vcenter as a flow mapping": FLOW + yaml[yaml.index("supervisor:"):],
        }
        for name, config in configs.items():
            with self.subTest(config=name):
                result, sent = self.upgrade(config)
                self.assertRun(result, 0, "0.5.0")
                self.assertEqual(sent["vcenter"]["address"], "192.0.2.3")
                self.assertEqual(sent["requiredPrivilege"], "Demo.Use")
                self.assertEqual(sent["idleSignOutMinutes"], 0)
                self.assertEqual(sent["toolboxImage"], image)

    def test_upgrade_this_run_wins(self):
        result, sent = self.upgrade(settings(requiredPrivilege="Demo.Use", idleSignOutMinutes=0), idle_sign_out="15")
        self.assertRun(result, 0)
        self.assertEqual((sent["requiredPrivilege"], sent["idleSignOutMinutes"]), ("Demo.Use", 15))

    def test_upgrade_toolbox_image(self):
        mirror = "mirror.example.com:5443/vks"
        default = mirror + "/vks-terminal/vks-terminal"
        # The installed image, and whether an upgrade with --registry keeps it. One from the
        # release's own repository moves to the release's.
        cases = {
            default + DIGEST: False,
            default + ":1.36-0.8.1" + DIGEST: False,
            default + ":1.36-0.8.1" + DEFAULT_DIGEST: False,
            mirror + "/vks-terminal/custom" + DIGEST: True,
            "mirror.example.com:5443/other/vks-terminal/vks-terminal:1" + DIGEST: True,
            "mirror.example.com:9443/vks/vks-terminal/vks-terminal" + DIGEST: True,
            "mirror.example.com/vks/vks-terminal/vks-terminal" + DIGEST: True,
        }
        for image, keeps in cases.items():
            with self.subTest(image=image):
                result, sent = self.upgrade(settings(toolboxImage=image), registry=mirror)
                self.assertRun(result, 0)
                self.assertEqual(sent.get("toolboxImage"), image if keeps else None)

    def test_upgrade_unreadable_settings(self):
        configs = {
            "not base64": b"not-valid",
            "not text": b"/////w==",
            "cut short": settings(idleSignOutMinutes=0)[:-5],
            "a list": "- a\n- b\n",
            "a sentence": "no settings here",
            "a value of several lines": "idleSignOutMinutes: 0\nrequiredPrivilege: >\n  Demo.Use\n",
            "a continued value": "idleSignOutMinutes: 0\nrequiredPrivilege: Demo\n  .Use\n",
            "a flow mapping of another shape": "vcenter: {host: a, address: {b: c}}\n",
            "twice": "idleSignOutMinutes: 0\nidleSignOutMinutes: 5\n",
            "JSON of another shape": '{"vcenter": "x", "requiredPrivilege": ["a"]}',
            "no number": settings(idleSignOutMinutes="soon"),
        }
        for name, config in configs.items():
            with self.subTest(config=name):
                self.fake.changes = []
                result, _ = self.upgrade(config)
                self.assertRun(result, 1, "othing changed")
                self.assertEqual(self.fake.changes, [])
                self.assertEqual(self.fake.installed, "0.4.0")
                result, sent = self.upgrade(config, "reset-settings", idle_sign_out="5")
                self.assertRun(result, 0)
                self.assertEqual(sent["idleSignOutMinutes"], 5)
                self.assertNotIn("requiredPrivilege", sent)

    def test_upgrade_unreadable_but_given(self):
        """What this run gives again need not be read."""
        config = "vcenter: [192.0.2.3]\nidleSignOutMinutes: 0\n"
        result, sent = self.upgrade(config, vcenter_address="192.0.2.9")
        self.assertRun(result, 0)
        self.assertEqual((sent["vcenter"]["address"], sent["idleSignOutMinutes"]), ("192.0.2.9", 0))

    # --- Status (V20) ---

    def test_status(self):
        self.fake.install(settings())
        self.assertRun(self.run_installer("status"), 0, "Service: CONFIGURED, version 0.4.0", "Plugin: registered")
        # Only the first answer counts: a second read could fail.
        self.fake.faults = [("GET", INSTALLED, [None, 503])]
        self.assertRun(self.run_installer("status"), 0, "Service: CONFIGURED, version 0.4.0")
        self.fake.faults = [("GET", INSTALLED, [503, 503, None])]
        self.assertRun(self.run_installer("status"), 0, "Service: CONFIGURED, version 0.4.0")
        for code in (503, 403):
            self.fake.faults = [("GET", INSTALLED, [code])]
            code, said = self.run_installer("status")
            self.assertEqual(code, 1, said)
            self.assertNotIn("Service:", said)
        self.fake.reset()
        self.assertRun(self.run_installer("status"), 0, "Service: not installed", "Plugin: not registered")

    # --- Remove (V04) ---

    def installed_with_pods(self):
        self.fake.install(settings())
        self.fake.objects |= {"pods/toolbox-a", "pods/toolbox-b"}

    def test_remove(self):
        self.installed_with_pods()
        result = self.run_installer("remove")
        self.assertRun(result, 0, "Removed", f"keeps the service's vSphere Namespace, {NAMESPACE}")
        self.assertEqual((self.fake.objects, self.fake.installed, self.fake.versions, self.fake.registered), (set(), None, [], False))
        # Again, with nothing left but the vSphere Namespace.
        self.assertRun(self.run_installer("remove"), 0, "Removed")

    def test_remove_reports_what_is_left(self):
        pods, pod, secret = f"{OBJECTS}/pods", f"{OBJECTS}/pods/toolbox-a", f"{OBJECTS}/secrets/vks-terminal-vcenter-tls"
        cases = {
            "a refused pod": ([("DELETE", pod, [403])], set(), ["pods/toolbox-a: HTTP 403 made-up refusal 403"]),
            "a refused Secret": ([("DELETE", secret, [403])], set(), ["secrets/vks-terminal-vcenter-tls: HTTP 403"]),
            "a stuck pod": ([], {"pods/toolbox-a"}, ["pods/toolbox-a: still being deleted"]),
            "a Supervisor that fails": ([("DELETE", secret, [503])], set(), ["secrets/vks-terminal-vcenter-tls: HTTP 503"]),
            "pods that cannot be listed": ([("GET", pods, [403])], set(), ["the toolbox pods, which could not be listed: HTTP 403"]),
        }
        for name, (faults, stuck, left) in cases.items():
            with self.subTest(case=name):
                self.fake.reset()
                self.installed_with_pods()
                self.fake.faults, self.fake.stuck = faults, stuck
                result = self.run_installer("remove")
                self.assertRun(result, 1, "Not everything is removed", NAMESPACE, *left)
                self.assertNotIn("==> Removed", result[1])
                # What could be deleted is gone, and only that is reported.
                self.assertNotIn("toolbox-b:", result[1])
                # Once the cause is gone, another run removes the rest.
                self.fake.faults, self.fake.stuck = [], set()
                self.assertRun(self.run_installer("remove"), 0, "Removed")
                self.assertEqual(self.fake.objects, set())

    def test_remove_waits(self):
        """A DELETE that fails for a moment, and a pod that takes a while, are not left behind."""
        self.installed_with_pods()
        self.fake.faults = [("DELETE", f"{OBJECTS}/pods/toolbox-a", [503, 503, 200, 200, None])]
        self.assertRun(self.run_installer("remove"), 0, "Removed")
        self.assertEqual(self.fake.objects, set())

    def test_remove_namespace_unknown(self):
        self.installed_with_pods()
        self.fake.faults = [("GET", "/api/v1/namespaces", [403])]
        self.assertRun(self.run_installer("remove"), 1, "HTTP 403")
        self.assertEqual(self.fake.changes, [])

    # --- The whole inventory (V04) ---

    def test_status_shows_everything(self):
        self.installed_with_pods()
        self.fake.others.add("widgets.example.vmware.com/someone-elses")
        self.fake.faults = [("GET", rf"{OBJECTS.replace('/api/v1', '/apis/rbac.authorization.k8s.io/v1')}/roles", [403])]
        self.assertRun(self.run_installer("status"), 0, "In vCenter: the service", "versions 0.4.0",
                       "pods/toolbox-a", "deployments.apps/vks-terminal-vcenter", "secrets/vks-terminal-vcenter-tls",
                       "rolebindings.rbac.authorization.k8s.io/vks-terminal-vcenter",
                       "Other objects in", "serviceaccounts/default", "widgets.example.vmware.com/someone-elses",
                       "could not be listed", "roles.rbac.authorization.k8s.io: HTTP 403")
        self.fake.reset()
        self.fake.namespace = True
        self.fake.objects = {"secrets/vks-terminal-vcenter-tls"}
        self.assertRun(self.run_installer("status"), 0, "Service: not installed", "In vCenter: no service",
                       "Plugin: not registered", "secrets/vks-terminal-vcenter-tls")

    def test_remove_sweeps_what_else_is_left(self):
        """What the uninstall leaves, of any type, goes too, by name or label; nothing else does."""
        self.installed_with_pods()
        left = {"replicasets.apps/vks-terminal-vcenter-0ld12", "configmaps/vks-terminal-vcenter-settings-old",
                "widgets.example.vmware.com/labelled-x"}
        self.fake.objects |= left
        self.fake.others.add("widgets.example.vmware.com/someone-elses")
        result = self.run_installer("remove")
        self.assertRun(result, 0, "Deleting what else is left", "Removed", "Left alone in", "widgets.example.vmware.com/someone-elses")
        self.assertEqual(self.fake.objects, set())
        self.assertIn("widgets.example.vmware.com/someone-elses", self.fake.others)
        self.assertIn(f"DELETE {OBJECTS.replace('/api/v1', '/apis/example.vmware.com/v1')}/widgets/labelled-x", self.fake.changes)

    def test_remove_reports_leftovers_of_any_kind(self):
        roles = OBJECTS.replace("/api/v1", "/apis/rbac.authorization.k8s.io/v1") + "/roles"
        widgets = OBJECTS.replace("/api/v1", "/apis/example.vmware.com/v1") + "/widgets"
        cases = {
            "an object the sweep finds that stays": (
                lambda f: (f.objects.add("replicasets.apps/vks-terminal-vcenter-0ld12"), f.stuck.add("replicasets.apps/vks-terminal-vcenter-0ld12")),
                ["replicasets.apps/vks-terminal-vcenter-0ld12: still being deleted"]),
            "a plugin that stays registered": (
                lambda f: setattr(f, "unregister_ignored", True), ["the vSphere Client plugin", "still registered"]),
            "a type of VKS Terminal's that cannot be listed": (
                lambda f: f.faults.append(("GET", roles, [403])),
                ["roles.rbac.authorization.k8s.io: HTTP 403", "could not be listed, so it could not be checked"]),
        }
        for name, (arrange, left) in cases.items():
            with self.subTest(case=name):
                self.fake.reset()
                self.installed_with_pods()
                arrange(self.fake)
                result = self.run_installer("remove")
                self.assertRun(result, 1, "Not everything is removed", *left)
                self.assertNotIn("==> Removed", result[1])
                self.fake.faults, self.fake.stuck, self.fake.unregister_ignored = [], set(), False
                self.assertRun(self.run_installer("remove"), 0, "Removed")
        with self.subTest(case="a type VKS Terminal does not make that cannot be listed"):
            self.fake.reset()
            self.installed_with_pods()
            self.fake.faults = [("GET", widgets, [403])]
            self.assertRun(self.run_installer("remove"), 0, "Removed", "which VKS Terminal does not make", "widgets.example.vmware.com: HTTP 403")

    # --- One Supervisor per vCenter ---

    def test_install_refuses_a_second_supervisor(self):
        self.fake.second_supervisor()
        self.fake.registered = True
        self.assertRun(self.run_installer("install", supervisor="test"), 1, "Supervisor other has VKS Terminal for vCenter already", "Nothing changed")
        self.assertEqual(self.fake.changes, [])
        self.assertRun(self.run_installer("register", supervisor="test"), 1)
        self.assertEqual(self.fake.changes, [])

    def test_remove_with_two_supervisors(self):
        self.installed_with_pods()
        self.fake.second_supervisor()
        # The plugin and the service in vCenter stay while the other Supervisor has the service.
        result = self.run_installer("remove", supervisor="test")
        self.assertRun(result, 1, "the service on Supervisor other: remove it there with", "upervisor other")
        self.assertEqual((self.fake.installed, self.fake.objects, self.fake.registered, self.fake.versions), (None, set(), True, ["0.4.0"]))
        self.assertNotIn("UnregisterExtension", " ".join(self.fake.changes))
        # Without --supervisor, the one that still has it.
        result = self.run_installer("remove")
        self.assertRun(result, 0, "Supervisor other has the service", "Removed")
        self.assertEqual((self.fake.elsewhere, self.fake.registered, self.fake.versions), (set(), False, []))

    def test_remove_on_a_supervisor_without_it(self):
        self.fake.second_supervisor()
        self.fake.registered, self.fake.versions = True, ["0.4.0"]
        self.assertRun(self.run_installer("remove", supervisor="test"), 1, "Supervisor test does not have the service", "Nothing changed")
        self.assertEqual(self.fake.changes, [])

    # --- Register again, keep the service, a private registry, a name that does not resolve ---

    def test_register(self):
        self.fake.install(settings())
        self.fake.registered = False
        self.assertRun(self.run_installer("register"), 0, "RegisterExtension", "version 0.4.0", "registered: reload the vSphere Client")
        self.assertEqual([c.rsplit("/", 1)[1] for c in self.fake.changes], ["RegisterExtension"])
        self.assertRun(self.run_installer("register"), 0, "UpdateExtension")
        self.fake.reset()
        self.assertRun(self.run_installer("register"), 1, "the service is not installed on Supervisor test")
        self.assertEqual(self.fake.changes, [])

    def test_remove_keeps_the_service(self):
        self.installed_with_pods()
        self.assertRun(self.run_installer("remove", "keep_service"), 0, "Removed", "vCenter keeps the service")
        self.assertEqual((self.fake.installed, self.fake.objects, self.fake.registered, self.fake.versions), (None, set(), False, ["0.4.0"]))
        self.assertRun(self.run_installer("status"), 0, "Service: not installed", "In vCenter: the service", "versions 0.4.0")
        self.assertRun(self.run_installer("status", "keep_service"), 1, "goes with")

    def test_install_from_a_registry(self):
        mirror = "mirror.example.com:5443/vks"
        self.assertRun(self.run_installer("install", registry=mirror + "/"), 0, f"Images from {mirror}")
        self.assertIn(f"image: {mirror}/vks-terminal-vcenter/vks-terminal-vcenter{DIGEST}", self.fake.package)
        self.assertIn(f"toolboxImage: {mirror}/vks-terminal/vks-terminal{DEFAULT_DIGEST}", self.fake.package)
        self.assertNotIn("ghcr.io", self.fake.package)
        self.fake.reset()
        for registry in ("Mirror.example.com", "https://mirror.example.com", "mirror.example.com//vks"):
            with self.subTest(registry=registry):
                self.assertRun(self.run_installer("install", registry=registry), 1, "must look like registry.example.com")
        # A file that names no image on GitHub's registry has nothing to pull from the mirror.
        (self.folder / "other").mkdir(exist_ok=True)
        (self.folder / "other" / "supervisor-service.yaml").write_text(PACKAGE.replace("ghcr.io/", "registry.example.com/"))
        self.assertRun(self.run_installer("install", registry=mirror, files=str(self.folder / "other")), 1, "names no image to pull from")
        self.assertRun(self.run_installer("install", files=str(self.folder / "none")), 1, "cannot read")
        self.assertEqual((self.fake.changes, self.fake.sessions), ([], []))

    def test_resolve(self):
        self.needs("bash", "go")
        port = self.fake.address.rsplit(":", 1)[1]
        self.fake.install(settings())
        name = f"vcenter.test:{port}"
        self.assertRun(self.run_installer("status", vcenter=name, resolve=f"{name}:127.0.0.1"), 0, f"Signing in to vCenter {name}", "Service: CONFIGURED")
        self.fake.sessions = []
        code, said = self.run_installer("status", vcenter=name)
        self.assertEqual((code, self.fake.sessions), (1, []), said)

    # --- What it is given, and what it refuses before it connects ---

    def test_refuses(self):
        cases = {
            "two things at once": (("status", "remove"), {}, "one of"),
            "minutes that are not": (("install",), {"idle_sign_out": "601"}, "takes minutes, 0 to 600"),
            "an image without a digest": (("install",), {"toolbox_image": "registry.example.com/toolbox:1"}, "has no digest"),
            "an address that is not a host": (("status",), {"vcenter": "https://vc.example.com/ui"}, "must be a host name"),
            "a CA file that is not one": (("status",), {"ca": str(self.folder / "supervisor-service.yaml")}, "is not a PEM certificate file"),
            "a user name with a password in it": (("status",), {"user": "administrator@vsphere.local:secret"}, "unexpected characters in the user name"),
        }
        for name, (modes, options, said) in cases.items():
            with self.subTest(case=name):
                self.assertRun(self.run_installer(*modes, **options), 1, said)
        self.assertEqual(self.fake.sessions, [])

    # --- On a terminal, and without one ---

    def fingerprint(self):
        """The SHA-256 fingerprint of the fake vCenter's CA, as the installers show it."""
        der = ssl.PEM_cert_to_DER_cert((self.folder / "ca.pem").read_text())
        return ":".join(f"{b:02X}" for b in hashlib.sha256(der).digest())

    def test_asks_on_the_terminal(self):
        """With nothing given, it asks for everything, on the terminal and not on standard input; it
        shows the CA it would trust; and the password does not show."""
        self.needs("bash", "go", posix=True)
        user, password = "administrator@vsphere.local", "a made-up secret"
        answers = [("vCenter's address (e.g. vcenter.example.com): ", self.fake.address),
                   ("vSphere user (e.g. administrator@vsphere.local): ", user),
                   ("Trust this CA for vCenter? [y/N] ", "y"),
                   (f"Password for {user} (hidden): ", password),
                   (f"and register its plugin in vCenter {self.fake.address}? [y/N] ", "yes")]
        code, shown = self.run_on_terminal(answers, "install", yes=False, password=None, vcenter=None, user=None, ca=None)
        self.assertRun((code, shown), 0, "Test CA", f"SHA-256 fingerprint {self.fingerprint()}", "registered: reload the vSphere Client")
        self.assertNotIn(password, shown)
        self.assertEqual((self.fake.signed_in, self.fake.installed), (f"{user}:{password}", "0.5.0"))

    def test_no_is_no(self):
        self.needs("bash", "go", posix=True)
        # A CA is trusted only on a yes, which --yes does not give; without it, nobody signs in.
        for answer in ("", "n", "yes please"):
            with self.subTest(trust=answer):
                code, shown = self.run_on_terminal([("Trust this CA for vCenter? [y/N] ", answer)], "install", ca=None)
                self.assertRun((code, shown), 1, "CA not trusted: pass it with --ca FILE")
                self.assertEqual((self.fake.sessions, self.fake.changes), ([], []))
        # Anything but yes to the question about the change itself changes nothing, and signs out.
        code, shown = self.run_on_terminal([("? [y/N] ", "n")], "install", yes=False)
        self.assertRun((code, shown), 1, "nothing changed")
        self.assertEqual((self.fake.changes, self.fake.sessions[-1]), ([], "DELETE /api/session"))
        self.fake.install(settings())
        code, shown = self.run_on_terminal([("? [y/N] ", "")], "remove", yes=False)
        self.assertRun((code, shown), 1, "nothing changed")
        self.assertEqual((self.fake.changes, self.fake.installed), ([], "0.4.0"))

    def test_without_a_terminal(self):
        """Where it cannot ask, it says what to pass instead, and changes nothing."""
        self.needs("bash", "go")
        cases = {
            "no vCenter": ({"vcenter": None}, "pass --vcenter HOST, or run this in a terminal"),
            "no user": ({"user": None}, "pass --user USER, or run this in a terminal"),
            "no password": ({"password": None}, "set VSPHERE_PASSWORD, or run this in a terminal"),
            "no yes": ({"yes": False}, "Answer in a terminal, or pass --yes."),
            "no CA": ({"ca": None}, f"SHA-256 fingerprint {self.fingerprint()}. Once you have checked that, pass the CA with --ca FILE, or answer in a terminal."),
        }
        for name, (options, said) in cases.items():
            with self.subTest(case=name):
                self.fake.reset()
                self.assertRun(self.run_installer("install", terminal=False, **options), 1, said)
                self.assertEqual(self.fake.changes, [])

    def test_vcenter_refuses(self):
        """What vCenter refuses ends the run, with what vCenter said; what it is still checking is tried again."""
        services, on_supervisor = CATALOG.rsplit("/", 1)[0], INSTALLED.rsplit("/", 1)[0]
        checking = (400, "The signature verification of the package is in progress")
        cases = {
            # name: (installed before, mode, faults, exit code, what it says, the version installed after)
            "the sign-in": (None, "status", [("POST", "/api/session", [401])], 1, ["vCenter did not accept the user name or password"], None),
            "the service": (None, "install", [("POST", services, [400])], 1, ["vCenter refused the service:", "made-up refusal 400"], None),
            "the version": ("0.4.0", "install", [("POST", CATALOG + "/versions", [400])], 1, ["vCenter refused the version:", "made-up refusal 400"], "0.4.0"),
            "the install": (None, "install", [("POST", on_supervisor, [400])], 1, ["vCenter refused the install:", "made-up refusal 400"], None),
            "the install, while it checks": (None, "install", [("POST", on_supervisor, [checking, checking, None])], 0,
                                             ["vCenter is still checking the service (try 2); waiting 20 s", "registered: reload"], "0.5.0"),
            "the install, checking for too long": (None, "install", [("POST", on_supervisor, [checking])], 1,
                                                   ["(try 8)", "vCenter refused the install:", "signature verification"], None),
            "the upgrade": ("0.4.0", "install", [("PUT", INSTALLED, [400])], 1, ["vCenter refused the upgrade:", "made-up refusal 400"], "0.4.0"),
            "the upgrade, while it checks": ("0.4.0", "install", [("PUT", INSTALLED, [checking, None])], 0,
                                             ["vCenter is still checking the new version (try 1); waiting 20 s", "registered: reload"], "0.5.0"),
            "the upgrade to an older version": ("0.4.0", "install", [("PUT", INSTALLED, [(400, "Version 0.5.0 is not compatible with 0.4.0")])], 1,
                                                ["vCenter refused the upgrade to 0.5.0: it upgrades only to a newer version"], "0.4.0"),
            "the uninstall": ("0.4.0", "remove", [("DELETE", INSTALLED, [400])], 1, ["vCenter refused the uninstall:", "made-up refusal 400"], "0.4.0"),
            "its versions": ("0.4.0", "status", [("GET", CATALOG + "/versions", [500])], 1, ["HTTP 500", "made-up refusal 500"], "0.4.0"),
            "its Supervisors": ("0.4.0", "status", [("GET", ".*/supervisors/summaries", [403])], 1, ["vCenter lists no Supervisors:", "made-up refusal 403"], "0.4.0"),
        }
        for name, (installed, mode, faults, code, says, after) in cases.items():
            with self.subTest(case=name):
                self.fake.reset()
                if installed:
                    self.fake.install(settings(), installed)
                self.fake.faults = faults
                self.assertRun(self.run_installer(mode), code, *says)
                self.assertEqual(self.fake.installed, after)
                # Whatever ends the run, the sessions it has are signed out.
                self.assertEqual([c.rsplit("/", 1)[1] for c in self.fake.sessions if "wcp" not in c][2:],
                                 [] if name == "the sign-in" else ["Logout", "session"])

    def test_no_such_supervisor(self):
        self.fake.install(settings())
        self.assertRun(self.run_installer("status", supervisor="another"), 1, "vCenter has no Supervisor another (it has: test)")
        self.fake.supervisors = {}
        self.assertRun(self.run_installer("status"), 1, "vCenter has no Supervisor (it has: none)")
        self.assertRun(self.run_installer("install"), 1, "vCenter has no Supervisor (it has: none)")
        self.assertEqual(self.fake.changes, [])

    def test_interrupted(self):
        """Ctrl-C signs its sessions out."""
        self.needs("bash", "go", posix=True)
        self.fake.install(settings())
        self.fake.slow = [("GET", ".*/supervisors/summaries", 30)]
        args, env = self.command("status")
        with subprocess.Popen(args, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                              start_new_session=True) as run:
            deadline = time.time() + 60
            while len(self.fake.sessions) < 2 and time.time() < deadline:
                time.sleep(0.1)
            time.sleep(0.5)
            os.killpg(run.pid, signal.SIGINT)  # as a terminal does: to the installer and what it runs
            said = run.communicate(timeout=60)[0].decode()
        self.assertIn(run.returncode, (130, -signal.SIGINT), said)
        self.assertEqual([c.rsplit("/", 1)[1] for c in self.fake.sessions], ["session", "Login", "Logout", "session"], said)
        self.assertNotIn("Service:", said)


for name in SHELLS:
    globals()["Installer_" + name] = type("Installer_" + name, (Installer, unittest.TestCase), {"shell": name})

if __name__ == "__main__":
    unittest.main()
