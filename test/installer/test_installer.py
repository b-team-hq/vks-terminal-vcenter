# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0

"""Runs both installers, whole, against a fake vCenter on this machine (fake_vcenter.py), and
expects the same of each. Python 3.9 or later and openssl; no packages.

    python3 test/installer/test_installer.py             every shell found here
    SHELLS=bash,pwsh python3 test/installer/test_installer.py -v    these, or fail
"""

import json
import os
import pathlib
import shutil
import subprocess
import tempfile
import unittest

from fake_vcenter import INSTALLED, NAMESPACE, OBJECTS, FakeVCenter, make_certificate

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
# The shells to test: those that $SHELLS names, or all that are here.
SHELLS = [s for s in os.environ.get("SHELLS", "").split(",") if s]
if not SHELLS:
    SHELLS = [s for s in ("bash", "pwsh", "powershell") if shutil.which(s) and (os.name != "nt" or s != "bash")]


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

    def run_installer(self, mode, *flags, **options):
        """Runs the installer in self.shell: its exit code and what it said. flags and options are in
        bash's spelling, without dashes."""
        shell = self.shell
        options = {"vcenter": self.fake.address, "user": "administrator@vsphere.local",
                   "ca": str(self.folder / "ca.pem"), **options}
        if mode == "install":
            options["files"] = str(self.folder)
        env = {**os.environ, "VSPHERE_PASSWORD": "made-up"}
        if shell == "bash":
            env["PATH"] = f"{self.folder / 'bin'}{os.pathsep}{env['PATH']}"
            args = ["bash", str(REPO / "install-vks-terminal"), f"--{mode}", "--yes", *(f"--{f}" for f in flags)]
            for name, value in options.items():
                args += [f"--{name.replace('_', '-')}", value]
        else:
            def spell(name):
                return "-" + {"vcenter": "VCenter", "vcenter_address": "VCenterAddress"}.get(
                    name, "".join(w.capitalize() for w in name.replace("-", "_").split("_")))

            quoted = " ".join([spell(mode), "-Yes", *map(spell, flags)] +
                              [f"{spell(n)} '{v}'" for n, v in options.items()])
            args = [shell, "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command",
                    f"function global:Start-Sleep {{}}; & '{REPO / 'install-vks-terminal.ps1'}' {quoted}; exit $LASTEXITCODE"]
        run = subprocess.run(args, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                             stderr=subprocess.STDOUT, timeout=300)
        # PowerShell may wrap a long error: compare without line breaks.
        return run.returncode, " ".join(run.stdout.decode("utf-8", "replace").split())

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


for name in SHELLS:
    globals()["Installer_" + name] = type("Installer_" + name, (Installer, unittest.TestCase), {"shell": name})

if __name__ == "__main__":
    unittest.main()
