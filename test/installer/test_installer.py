# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0

"""Runs the installer, whole, against a fake vCenter on this machine (fake_vcenter.py). Python 3.9
or later and openssl; no packages.

    make -C installer build test                         builds it, and runs these
    INSTALL_VKS_TERMINAL=installer/dist/test/install-vks-terminal_Linux_x86_64 \\
        python3 test/installer/test_installer.py -v      these, with a build that is there

$INSTALL_VKS_TERMINAL is the installer to run: one of installer/dist/test/, whose waits between
tries take no time.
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

from fake_vcenter import CATALOG, INSTALLED, NAMESPACE, OBJECTS, SERVICE, FakeVCenter, make_certificate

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
# The installer to test: a build whose waits take no time (make -C installer build).
INSTALLER = os.environ.get("INSTALL_VKS_TERMINAL", "")
if not INSTALLER or not os.path.isfile(INSTALLER):
    sys.exit("test_installer.py: set INSTALL_VKS_TERMINAL to the installer to test, one of installer/dist/test/ "
             "(make -C installer build), or run make -C installer test")
INSTALLER = os.path.abspath(INSTALLER)
# What only Linux and macOS have: a terminal the tests can make, and Ctrl-C as a signal.
posix = unittest.skipUnless(os.name == "posix", "needs a terminal of its own, which the tests make on Linux and macOS only")


def settings(**more):
    """The settings the installer records, as JSON."""
    base = {"vcenter": {"host": "vc.example.com", "address": "", "caBundle": "x"}, "supervisor": {"endpoint": "192.0.2.1"}}
    base["vcenter"].update(more.pop("vcenter", {}))
    return json.dumps({**base, **more})


class Installer(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.folder = pathlib.Path(tempfile.mkdtemp())
        cls.addClassCleanup(shutil.rmtree, cls.folder, True)
        make_certificate(cls.folder)
        cls.fake = FakeVCenter(cls.folder)
        (cls.folder / "supervisor-service.yaml").write_text(PACKAGE)

    def command(self, mode, *flags, yes=True, password="made-up", **options):
        """The command line that runs the installer, and its environment. flags and options are
        without their dashes, and with _ for -; an option that is None is left out."""
        options = {"vcenter": self.fake.address, "user": "administrator@vsphere.local",
                   "ca": str(self.folder / "ca.pem"), **options}
        if mode == "install":
            options.setdefault("files", str(self.folder))
        options = {name: value for name, value in options.items() if value is not None}
        flags = (*(["yes"] if yes else []), *flags)
        # The installer talks to this machine only, whatever proxy the tests are run behind.
        env = dict(os.environ)
        for name in ("NO_PROXY", "no_proxy"):
            env[name] = ",".join(filter(None, [env.get(name), "127.0.0.1,localhost,vcenter.test"]))
        env.pop("VSPHERE_USER", None)
        env.pop("VSPHERE_PASSWORD", None)
        if password is not None:
            env["VSPHERE_PASSWORD"] = password
        args = [INSTALLER, f"--{mode}", *(f"--{f.replace('_', '-')}" for f in flags)]
        for name, value in options.items():
            args += [f"--{name.replace('_', '-')}", value]
        return args, env

    def run_installer(self, mode, *flags, terminal=None, **options):
        """Runs the installer: its exit code and what it said, on one line. terminal=False runs it
        where there is no terminal to ask on, for certain; otherwise it has the tests' own, if any."""
        args, env = self.command(mode, *flags, **options)
        apart = {}
        if terminal is False:
            apart = {"creationflags": 0x00000008} if os.name == "nt" else {"start_new_session": True}  # DETACHED_PROCESS
        run = subprocess.run(args, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                             stderr=subprocess.STDOUT, timeout=300, **apart)
        return run.returncode, " ".join(run.stdout.decode("utf-8", "replace").split())

    def run_on_terminal(self, answers, mode, *flags, **options):
        """Runs the installer on a terminal of its own, with nothing on its standard input, and
        types each of answers, (question, answer), once its question shows (on_terminal.py). Its
        exit code, and everything the terminal showed: what the installer said, and what was typed
        if it echoed."""
        args, env = self.command(mode, *flags, **options)
        run = subprocess.run([sys.executable, str(pathlib.Path(__file__).with_name("on_terminal.py")), json.dumps(answers), *args],
                             env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=300)
        return run.returncode, " ".join(run.stdout.decode("utf-8", "replace").split())

    def setUp(self):
        self.fake.reset()

    def assertRun(self, result, code, *said):
        self.assertEqual(result[0], code, result[1])
        for text in said:
            self.assertIn(text, result[1])

    # --- Install ---

    def test_first_install(self):
        result = self.run_installer("install")
        self.assertRun(result, 0, "registered: reload the vSphere Client",
                       # Then everything --status shows, held against what an install makes.
                       "==> Checking what is there against what an install makes", "Service: CONFIGURED, version 0.5.0",
                       "versions 0.5.0", "Plugin: registered, version 0.5.0", "deployments.apps/vks-terminal-vcenter",
                       "vCenter's own objects for the service in", "github.io.0.5.0",
                       f"Left out here, as not VKS Terminal for vCenter's (--status lists them): 3 other objects in {NAMESPACE}",
                       "Everything an install makes is there, each found the way --remove finds it")
        self.assertNotIn("kube-root-ca.crt", result[1])
        self.assertEqual(self.fake.installed, "0.5.0")
        sent = self.fake.sent_settings()
        self.assertNotIn("toolboxImage", sent)
        self.assertIn("BEGIN CERTIFICATE", sent["vcenter"]["caBundle"])

    def test_install_checks_what_it_made(self):
        """An install ends with the inventory: it fails, installed, if what is there is not what an
        install makes, or cannot be checked."""
        roles = OBJECTS.replace("/api/v1", "/apis/rbac.authorization.k8s.io/v1") + "/roles"
        widgets = OBJECTS.replace("/api/v1", "/apis/example.vmware.com/v1") + "/widgets"
        pods = f"{OBJECTS}/pods"
        cases = {
            "an object that is not there": (
                lambda f: f.unmade.add("serviceaccounts/vks-terminal-vcenter"), 1, ["serviceaccounts/vks-terminal-vcenter: not there"]),
            "no server pod": (
                lambda f: f.unmade.update({"pods/vks-terminal-vcenter-5d8f7-x2x9q", "pods/vks-terminal-vcenter-7c9d1-k4m2p"}), 1,
                ["pods/vks-terminal-vcenter-…, the server's pod: not there"]),
            "a type of VKS Terminal's that cannot be listed": (
                lambda f: f.faults.append(("GET", roles, [403])), 1,
                ["roles.rbac.authorization.k8s.io: HTTP 403 made-up refusal 403 (could not be listed, so it could not be checked)"]),
            "a plugin that vCenter did not take": (
                lambda f: setattr(f, "registration_stale", True), 1, ["the plugin: registered at version 0.4.0", "not at version 0.5.0"]),
            "toolbox pods that cannot be listed": (
                lambda f: f.faults.append(("GET", pods, [None, None, 403])), 1, ["the toolbox pods, which could not be listed: HTTP 403"]),
            "a type VKS Terminal does not make that cannot be listed": (
                lambda f: f.faults.append(("GET", widgets, [403])), 0,
                ["1 types that could not be listed, none of them one that VKS Terminal for vCenter makes", "Everything an install makes is there"]),
        }
        for name, (arrange, code, says) in cases.items():
            with self.subTest(case=name):
                self.fake.reset()
                arrange(self.fake)
                self.fake.install(settings())
                result = self.run_installer("install")
                self.assertRun(result, code, "registered: reload the vSphere Client", *says)
                self.assertEqual(self.fake.installed, "0.5.0")
                if code:
                    self.assertIn("==> Installed, but not everything is as an install leaves it:", result[1])
                    self.assertIn("installed, but what is there differs from what an install makes, or could not be checked", result[1])
                    self.assertNotIn("Everything an install makes is there", result[1])
                # What cannot be listed is said once, not again as missing.
                self.assertNotIn("roles.rbac.authorization.k8s.io/vks-terminal-vcenter: not there", result[1])

    def test_upgrade_says_what_changed(self):
        """An upgrade says what is new and what is gone since before it, and what an older version left."""
        self.fake.install(settings())
        self.fake.objects |= {"pods/toolbox-a", "configmaps/vks-terminal-vcenter-settings-old"}
        result = self.run_installer("install")
        self.assertRun(result, 0, "Of those, not what this version's install makes", "configmaps/vks-terminal-vcenter-settings-old",
                       "New since before this run: pods/vks-terminal-vcenter-7c9d1-k4m2p, replicasets.apps/vks-terminal-vcenter-7c9d1",
                       "Gone since before this run: pods/vks-terminal-vcenter-5d8f7-x2x9q",
                       "Everything an install makes is there")
        # A toolbox pod is VKS Terminal's, and what an install leaves alone.
        self.assertIn("pods/toolbox-a", self.fake.objects)
        self.assertNotIn("pods/toolbox-a,", result[1].split("Of those")[1].split("vCenter's own")[0])

    def test_install_reaches_the_supervisor_first(self):
        """An install that cannot sign in to the Supervisor ends before it changes anything."""
        self.fake.faults = [("POST", "/wcp/login", [503])]
        self.assertRun(self.run_installer("install"), 1, "Supervisor")
        self.assertEqual((self.fake.changes, self.fake.installed), ([], None))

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

    def installed_with_pods(self, keeps_namespace=False):
        """The service installed, with two users' toolbox pods. keeps_namespace is a Supervisor that
        keeps the service's vSphere Namespace once the service is uninstalled; a real one deletes it."""
        self.fake.install(settings())
        self.fake.objects |= {"pods/toolbox-a", "pods/toolbox-b"}
        self.fake.keeps_namespace = keeps_namespace

    def assertPackagesLeftAlone(self):
        """vCenter's own objects for the service are vCenter's to delete: the installer does not try."""
        self.assertEqual([c for c in self.fake.changes if "/packages/" in c], [])

    def test_remove(self):
        """The Supervisor deletes the service's vSphere Namespace a while after the uninstall: the
        installer waits for that, and then nothing can be left in it."""
        self.installed_with_pods()
        result = self.run_installer("remove")
        self.assertRun(result, 0, f"Waiting for the Supervisor to delete the service's vSphere Namespace, {NAMESPACE}",
                       f"The Supervisor has deleted the service's vSphere Namespace, {NAMESPACE}, with everything in it",
                       "==> Removed: nothing of VKS Terminal for vCenter is left in vCenter or on Supervisor test")
        self.assertNotIn("Checking every object", result[1])
        self.assertEqual((self.fake.namespace, self.fake.objects, self.fake.installed, self.fake.versions, self.fake.registered),
                         (False, set(), None, [], False))
        self.assertPackagesLeftAlone()
        # Again, with nothing left.
        self.assertRun(self.run_installer("remove"), 0, "==> Removed: nothing of VKS Terminal for vCenter is left in vCenter")

    def test_remove_where_the_namespace_stays(self):
        """A Supervisor that keeps the vSphere Namespace: every object in it is checked, and what
        vCenter made there for the service is shown, left alone, and not counted as left."""
        self.installed_with_pods(keeps_namespace=True)
        package = "packages.data.packaging.carvel.dev/vks-terminal-vcenter.b-team-hq.github.io.0.4.0"
        result = self.run_installer("remove")
        self.assertRun(result, 0, f"The Supervisor keeps the service's vSphere Namespace, {NAMESPACE}",
                       "vCenter's own objects for the service in", package,
                       "Left alone in", "packages.data.packaging.carvel.dev/someone-elses.example.com.1.2.3",
                       f"==> Removed: nothing of VKS Terminal for vCenter is left in vCenter or on Supervisor test, and in {NAMESPACE} "
                       "only what vCenter made for the service")
        self.assertEqual((self.fake.namespace, self.fake.objects, self.fake.packages), (True, set(), {package}))
        self.assertPackagesLeftAlone()
        # Again, with nothing left but the vSphere Namespace: no waiting for what was not uninstalled now.
        result = self.run_installer("remove")
        self.assertRun(result, 0, "Removed", "keeps the service's vSphere Namespace")
        self.assertNotIn("Waiting for the Supervisor to delete", result[1])

    def test_remove_where_the_namespace_does_not_go(self):
        """A vSphere Namespace that the Supervisor is still deleting after ten minutes is left, and said."""
        self.installed_with_pods()
        self.fake.goes = 10**6
        result = self.run_installer("remove")
        self.assertRun(result, 1, "Not everything is removed", f"the vSphere Namespace {NAMESPACE}: the Supervisor is still deleting it, after 10 minutes")
        self.assertNotIn("github.io.0.4.0:", result[1])
        self.assertPackagesLeftAlone()
        # Once it has gone, another run finds nothing.
        self.fake.ending = []
        self.assertRun(self.run_installer("remove"), 0, "==> Removed: nothing of VKS Terminal for vCenter is left in vCenter")

    def test_remove_where_the_namespace_cannot_be_read(self):
        """A Supervisor that does not let the vSphere Namespace be read by its name: the list that
        found it says as much. One that does not say at all: what is in it now is checked, as where
        it stays."""
        self.installed_with_pods()
        self.fake.faults = [("GET", OBJECTS, [403])]
        self.assertRun(self.run_installer("remove"), 0, "The Supervisor has deleted the service's vSphere Namespace", "Removed")
        self.assertEqual(self.fake.namespace, False)
        self.fake.reset()
        self.installed_with_pods()
        self.fake.faults = [("GET", OBJECTS, [403]), ("GET", "/api/v1/namespaces", [None, 403])]
        result = self.run_installer("remove")
        self.assertRun(result, 0, f"The Supervisor did not say whether it keeps the service's vSphere Namespace, {NAMESPACE}: HTTP 403",
                       "Checking every object", "vCenter's own objects for the service in", "Removed")
        self.assertEqual(self.fake.objects, set())
        self.assertPackagesLeftAlone()

    def test_install_after_remove(self):
        """vCenter refuses to install the service again until it has finished deleting the vSphere
        Namespace the service had: the install waits for that, ten minutes at most."""
        self.installed_with_pods()
        self.assertRun(self.run_installer("remove"), 0, "Removed")
        result = self.run_installer("install")
        self.assertRun(result, 0, "vCenter is still deleting the vSphere Namespace the service had before: trying again every 10 s, "
                       "for 10 minutes at most", "registered: reload the vSphere Client")
        self.assertEqual(result[1].count("still deleting"), 1)
        self.assertEqual(self.fake.installed, "0.5.0")
        self.assertRun(self.run_installer("remove"), 0, "Removed")
        self.fake.refusals = 10**6
        self.assertRun(self.run_installer("install"), 1, "vCenter refused the install:", "is in terminating status")
        self.assertEqual(self.fake.installed, None)
        # In the middle of it: the Supervisor still shows the vSphere Namespace, and says that it is going.
        self.fake.reset()
        self.installed_with_pods()
        self.fake.installed, self.fake.ending = None, ["going"] * 4
        self.assertRun(self.run_installer("status"), 0, "Service: not installed", f"The Supervisor is deleting {NAMESPACE}")
        self.assertRun(self.run_installer("install"), 0, "still deleting the vSphere Namespace", "registered: reload the vSphere Client")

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
                self.installed_with_pods(keeps_namespace=True)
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
        self.installed_with_pods(keeps_namespace=True)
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
                       "vCenter's own objects for the service in", "packages.data.packaging.carvel.dev/vks-terminal-vcenter.b-team-hq.github.io.0.4.0",
                       "Other objects in", "serviceaccounts/default", "widgets.example.vmware.com/someone-elses",
                       "packages.data.packaging.carvel.dev/someone-elses.example.com.1.2.3",
                       "could not be listed", "roles.rbac.authorization.k8s.io: HTTP 403")
        self.fake.reset()
        self.fake.namespace = True
        self.fake.objects = {"secrets/vks-terminal-vcenter-tls"}
        self.assertRun(self.run_installer("status"), 0, "Service: not installed", "In vCenter: no service",
                       "Plugin: not registered", "secrets/vks-terminal-vcenter-tls")

    def test_remove_sweeps_what_else_is_left(self):
        """What the uninstall leaves, of any type, goes too, by name or label; nothing else does."""
        self.installed_with_pods(keeps_namespace=True)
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
                self.installed_with_pods(keeps_namespace=True)
                arrange(self.fake)
                result = self.run_installer("remove")
                self.assertRun(result, 1, "Not everything is removed", *left)
                self.assertNotIn("==> Removed", result[1])
                self.fake.faults, self.fake.stuck, self.fake.unregister_ignored = [], set(), False
                self.assertRun(self.run_installer("remove"), 0, "Removed")
        with self.subTest(case="a type VKS Terminal does not make that cannot be listed"):
            self.fake.reset()
            self.installed_with_pods(keeps_namespace=True)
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
        """The SHA-256 fingerprint of the fake vCenter's CA, as the installer shows it."""
        der = ssl.PEM_cert_to_DER_cert((self.folder / "ca.pem").read_text())
        return ":".join(f"{b:02X}" for b in hashlib.sha256(der).digest())

    @posix
    def test_asks_on_the_terminal(self):
        """With nothing given, it asks for everything, on the terminal and not on standard input; it
        shows the CA it would trust; and the password does not show."""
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

    @posix
    def test_no_is_no(self):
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
        # What a vCenter said that had been given the service a moment before, and took it a minute later.
        not_ready = (500, f"Failed to create Supervisor Service ({SERVICE}) version (0.5.0) on cluster (sup-1). "
                     "The service account is not ready. Please try again later.")
        waits = "vCenter is not ready to install the service yet (its service account): trying again every 10 s, for 5 minutes at most"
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
            "the install, while vCenter is not ready": (None, "install", [("POST", on_supervisor, [not_ready, not_ready, None])], 0,
                                                        [waits, "registered: reload"], "0.5.0"),
            "the install, not ready for too long": (None, "install", [("POST", on_supervisor, [not_ready])], 1,
                                                    [waits, "vCenter refused the install:", "The service account is not ready"], None),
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
                result = self.run_installer(mode)
                self.assertRun(result, code, *says)
                self.assertEqual(self.fake.installed, after)
                # What it waits for, it says once; and it gives up after 30 more tries.
                self.assertLessEqual(result[1].count("vCenter is not ready"), 1)
                if name == "the install, not ready for too long":
                    self.assertEqual(self.fake.changes.count(f"POST {on_supervisor}"), 31)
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

    @posix
    def test_interrupted(self):
        """Ctrl-C signs its sessions out."""
        self.fake.install(settings())
        self.fake.slow = [("GET", ".*/supervisors/summaries", 30)]
        args, env = self.command("status")
        with subprocess.Popen(args, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                              start_new_session=True) as run:
            deadline = time.time() + 60
            while len(self.fake.sessions) < 2 and time.time() < deadline:
                time.sleep(0.1)
            time.sleep(0.5)
            os.killpg(run.pid, signal.SIGINT)  # as a terminal does
            said = run.communicate(timeout=60)[0].decode()
        self.assertEqual(run.returncode, 130, said)
        self.assertEqual([c.rsplit("/", 1)[1] for c in self.fake.sessions], ["session", "Login", "Logout", "session"], said)
        self.assertNotIn("Service:", said)


if __name__ == "__main__":
    unittest.main()
