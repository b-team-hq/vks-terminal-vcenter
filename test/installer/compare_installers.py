# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0

"""Runs the installer tests (test_installer.py) once for each installer, keeps everything each run
said, its exit code and every call it made to the fake vCenter, and shows where the Go installer
differs from the scripts it replaces.

    SHELLS=bash,pwsh,go INSTALL_VKS_TERMINAL=... python3 test/installer/compare_installers.py [-v]

It compares go with the first other shell in $SHELLS (bash, as the reference), and that one with
the rest. It fails if the tests fail, or if go and the reference differ in a way that is not in
EXPECTED below. -v prints every difference, the expected ones too.
"""

import base64
import difflib
import json
import re
import sys
import unittest

import fake_vcenter
import test_installer

# What each run left: {shell: {(test, n): {"code", "said", "calls"}}}
RUNS = {}
# Differences between go and the reference that are meant: (pattern in the reference's line,
# pattern in go's line, why). A pair of lines that differ is expected if both patterns match.
EXPECTED = [
    (r"^curl: \(\d+\) ", r"^$", "curl's own line before the installer's error: Go gives the reason in its error"),
    (r"CN = Test CA", r"CN=Test CA", "the CA's name as openssl prints it (which differs between its versions), and as Go does"),
    (r" jq: error \(at ", r"^==> Service: ", "jq's own line before the installer's error, where vCenter cannot list the service's versions"),
]

calls = []
answer = fake_vcenter.FakeVCenter.answer


def recording(self, method, target, body):
    """Keeps the call, and what it sent: JSON as its values, the service's settings as their text."""
    sent = ""
    if body:
        try:
            value = json.loads(body)
            if "yaml_service_config" in value:
                value["yaml_service_config"] = base64.b64decode(value["yaml_service_config"]).decode()
            for part in value.get("extension", {}), *value.get("extension", {}).get("server", []):
                part.pop("lastHeartbeatTime", None)
            sent = " " + json.dumps(value, sort_keys=True)
        except (ValueError, AttributeError):
            sent = " (not JSON)"
    calls.append(f"{method} {target}{sent}")
    return answer(self, method, target, body)


fake_vcenter.FakeVCenter.answer = recording
run_installer = test_installer.Installer.run_installer
run_on_terminal = test_installer.Installer.run_on_terminal


def recorded(self, mode, *flags, **options):
    calls.clear()
    return record(self, run_installer(self, mode, *flags, **options))


def recorded_on_terminal(self, answers, mode, *flags, **options):
    calls.clear()
    return record(self, run_on_terminal(self, answers, mode, *flags, **options))


def record(self, result):
    code, said = result
    runs = RUNS.setdefault(self.shell, {})
    key = (self.id().split(".")[-1], sum(1 for k in runs if k[0] == self.id().split(".")[-1]))
    # Each shell's tests have a fake vCenter of their own, with its own address and certificates.
    port = self.fake.address.rsplit(":", 1)[1]
    same = said.replace(self.fake.address, "VCENTER").replace("vcenter.test:" + port, "VCENTER").replace(str(self.folder), "FOLDER")
    same = re.sub(r"\b[0-9A-F]{2}(:[0-9A-F]{2}){31}\b", "FINGERPRINT", same)
    made = re.compile(r"-----BEGIN CERTIFICATE-----.*?-----END CERTIFICATE-----")
    runs[key] = {"code": code, "said": same,
                 "calls": [made.sub("CERTIFICATE", c.replace(self.fake.address, "VCENTER")) for c in calls]}
    return code, said


test_installer.Installer.run_installer = recorded
test_installer.Installer.run_on_terminal = recorded_on_terminal


def sentences(said):
    """What a run said, a line for each thing it said (the tests join its lines)."""
    return re.sub(r" (==> |install-vks-terminal(\.ps1)?: )", r"\n\1", said).split("\n")


def differences(a, b, what):
    """The differences between two shells' runs, as (key, kind, text)."""
    found = []
    for key in sorted(set(RUNS[a]) | set(RUNS[b])):
        x, y = RUNS[a].get(key), RUNS[b].get(key)
        if x is None or y is None:
            found.append((key, "runs", f"only {a if y is None else b} ran this"))
            continue
        if x["code"] != y["code"]:
            found.append((key, "exit code", f"{a} {x['code']}, {b} {y['code']}"))
        for kind in what:
            left, right = (sentences(x["said"]), sentences(y["said"])) if kind == "said" else (x[kind], y[kind])
            if left != right:
                diff = [l for l in difflib.unified_diff(left, right, a, b, lineterm="", n=0) if not l.startswith(("---", "+++", "@@"))]
                found.append((key, kind, "\n".join(diff)))
    return found


def expected(text):
    """Whether a difference in what was said is all meant: each - line pairs with a + line in EXPECTED."""
    minus = [l[1:] for l in text.split("\n") if l.startswith("-")]
    plus = [l[1:] for l in text.split("\n") if l.startswith("+")]
    if len(minus) != len(plus):
        return False
    return all(any(re.search(r, m) and re.search(g, p) for r, g, _ in EXPECTED) for m, p in zip(minus, plus))


def main():
    verbose = "-v" in sys.argv
    shells = test_installer.SHELLS
    suite = unittest.defaultTestLoader.loadTestsFromModule(test_installer)
    result = unittest.TextTestRunner(verbosity=1).run(suite)
    if not result.wasSuccessful():
        return 1
    if "go" not in shells or len(shells) < 2:
        print("nothing to compare: SHELLS needs go and a shell")
        return 1
    reference = [s for s in shells if s != "go"][0]
    failed = 0
    print(f"\n=== go against {reference}: what was said, the exit codes, and the calls to vCenter and the Supervisor")
    for key, kind, text in differences(reference, "go", ["said", "calls"]):
        meant = kind == "said" and expected(text)
        if not meant:
            failed += 1
        if verbose or not meant:
            print(f"\n{key[0]} (run {key[1] + 1}), {kind}{' (expected)' if meant else ''}:\n{text}")
    print(f"\n{failed} difference(s) between go and {reference} that are not expected")
    for other in [s for s in shells if s not in ("go", reference)]:
        found = differences(reference, other, ["said", "calls"] if verbose else ["calls"])
        codes = [f for f in found if f[1] == "exit code"]
        print(f"\n=== {other} against {reference}: {len(codes)} exit code(s) differ, {len(found) - len(codes)} run(s) differ in their calls")
        if verbose:
            for key, kind, text in found:
                print(f"\n{key[0]} (run {key[1] + 1}), {kind}:\n{text}")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
