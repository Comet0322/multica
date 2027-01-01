"""The gate blocks a high or critical advisory whichever scanner lists it.

    python3 -m unittest discover -s ci
"""
import json
import os
import tempfile
import types
import unittest
from unittest import mock

import gate
import scanners

CLEAN = {"pnpm": {"advisories": {}}, "osv": {"results": []}, "trivy": {"Results": []}, "govulncheck": []}
PNPM_HIGH = {"advisories": {"1": {"module_name": "a", "severity": "high", "github_advisory_id": "GHSA-a",
                                  "findings": [{"version": "1.0.0"}], "patched_versions": ">=1.0.1"}}}


def osv_go(severity="", score="", vuln_id="GO-2000-0001", name="example.com/unused"):
    return {"results": [{"packages": [{
        "package": {"ecosystem": "Go", "name": name, "version": "1.0.0"},
        "groups": [{"ids": [vuln_id], "max_severity": score}],
        "vulnerabilities": [{"id": vuln_id, "database_specific": {"severity": severity} if severity else {}}]}]}]}


def trivy_go(severity, name="example.com/unused"):
    return {"Results": [{"Type": "gomod", "Vulnerabilities": [
        {"PkgName": name, "InstalledVersion": "v1.0.0", "VulnerabilityID": "CVE-1", "Severity": severity}]}]}


class GateTest(unittest.TestCase):
    def blocks(self, **answers):
        answers = {**CLEAN, **answers}

        def fake(cmd, **_):
            if cmd[0] == "docker":
                out = json.dumps(answers["osv" if "scan" in cmd else "trivy"])
            elif cmd[0] == "pnpm":
                out = json.dumps(answers["pnpm"])
            else:
                out = "".join(map(json.dumps, [{"config": {}}] + answers["govulncheck"]))
            return types.SimpleNamespace(stdout=out, stderr="", returncode=0)

        with tempfile.TemporaryDirectory() as repo:
            os.makedirs(os.path.join(repo, "server"))
            with open(os.path.join(repo, "server/go.mod"), "w") as fh:
                fh.write("module m\n\ngo 1.26.0\n")
            with mock.patch.object(scanners.common, "sh", fake), mock.patch.object(scanners.os.path, "exists",
                                                                                   return_value=True), \
                    mock.patch.object(scanners.os, "makedirs"), mock.patch.object(scanners, "builder_versions",
                                                                                  return_value=set()):
                rows = scanners.scan(repo).values()
        return any(gate.blocking(r) for r in rows)

    def test_high_and_critical_block_from_every_source(self):
        self.assertTrue(self.blocks(pnpm=PNPM_HIGH))
        self.assertTrue(self.blocks(osv=osv_go(severity="HIGH")))
        self.assertTrue(self.blocks(osv=osv_go(score="9.8")))
        self.assertTrue(self.blocks(osv=osv_go(severity="CRITICAL", name="stdlib")))
        self.assertTrue(self.blocks(osv=osv_go(vuln_id="MAL-2000-1")))
        self.assertTrue(self.blocks(trivy=trivy_go("HIGH")))
        self.assertTrue(self.blocks(trivy=trivy_go("CRITICAL", name="stdlib")))
        reachable = {"finding": {"osv": "GO-1", "trace": [{"module": "m", "version": "v1.0.0", "function": "F"}]}}
        self.assertTrue(self.blocks(govulncheck=[reachable]))

    def test_lower_and_unrated_do_not_block(self):
        self.assertFalse(self.blocks())
        self.assertFalse(self.blocks(osv=osv_go(severity="MODERATE")))
        self.assertFalse(self.blocks(osv=osv_go()))
        self.assertFalse(self.blocks(trivy=trivy_go("UNKNOWN")))
        unused = {"finding": {"osv": "GO-1", "trace": [{"module": "m", "version": "v1.0.0"}]}}
        self.assertFalse(self.blocks(govulncheck=[unused]))


if __name__ == "__main__":
    unittest.main()
