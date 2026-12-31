import json
import subprocess
import tempfile
import unittest
from pathlib import Path

import policy
import publish
import report


class Gates(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)

    def test_missing_and_malformed_fail(self):
        (self.root / "commit").write_text("a")
        (self.root / "semgrep.json").write_text("{}")
        (self.root / "semgrep.exit").write_text("0")
        result = report.report(self.root, "a", 1)
        self.assertEqual(set(result["blocked"]), publish.SCANNERS)
        self.assertEqual(set(result["scanners"]), publish.SCANNERS)
        with self.assertRaises(ValueError):
            report.report(self.root, "b", 1)

    def test_text_match_reports_finding_without_echoing_values(self):
        (self.root / "text.exit").write_text("1")
        (self.root / "text.json").write_text("credscan_text: 1 findings\n")
        (self.root / "text-results.json").write_text(json.dumps([
            {"rule": "CRED-DEFAULT", "file": "example.test.ts", "line": 4, "value": "fixture value"}
        ]))
        row = report.check(self.root, "text", 1)
        self.assertEqual(row, {"findings": 1, "files": {"example.test.ts": 1}, "blocked": 1})

    def test_new_rule_and_incomplete_coverage(self):
        data = {"version": "1.189.0", "paths": {"scanned": ["file"]}, "skipped_rules": [],
                "errors": [{"type": "Timeout"}],
                "results": [{"check_id": "test.unreviewed", "extra": "private snippet"}]}
        (self.root / "semgrep.json").write_text(json.dumps(data))
        (self.root / "semgrep.exit").write_text("0")
        row = report.check(self.root, "semgrep", 1)
        self.assertEqual(row["new"], ["semgrep:unreviewed"])
        self.assertEqual(row["blocked"], 2)
        self.assertNotIn("private snippet", str(row))

    def test_policy_diagnostics(self):
        lines = list(policy.diagnostics("ERR_PNPM_NO_MATURE_VERSION released 2026-12-29T00:00:00Z"))
        self.assertEqual(lines[-1], "Earliest age retry 2027-01-05T00:00:00+00:00")
        self.assertIn("ERR_PNPM_NO_MATURE_VERSION", lines)

    def test_scoped_scan_review_leaves_the_same_rule_elsewhere_pending(self):
        key = "gosec:G702"
        pending, reviewed = report.review([key, key], [("relay.go", 20), ("other.go", 20)],
                                          {key + ":relay.go:20": "Intentional host CLI relay."})
        self.assertEqual(pending, [key])
        self.assertEqual(reviewed, [{"rule": key, "file": "relay.go", "line": 20,
                                     "reason": "Intentional host CLI relay."}])

    def test_advisory_preserves_all_major_specific_fixes(self):
        data = {"metadata": {"totalDependencies": 2}, "advisories": {
            str(major): {"github_advisory_id": "GHSA-test", "module_name": "lib",
                         "patched_versions": f">={major}.1.1", "findings": [{"version": f"{major}.1.0"}]}
            for major in (7, 8)}}
        (self.root / "pnpm-audit.json").write_text(json.dumps(data))
        (self.root / "pnpm-audit.exit").write_text("1")
        row = report.check(self.root, "pnpm-audit", 1)
        self.assertEqual(row["blocked"], 1)
        self.assertEqual([fix["minimum"] for fix in row["advisories"]["GHSA-test"]], [">=7.1.1", ">=8.1.1"])

    def test_input_and_non_overwrite(self):
        run = report.HERE / "run.sh"
        for tag in ("v0.11.0; exit 0", "v0.11.0"):
            self.assertNotEqual(
                                subprocess.run(["bash", run, tag, "typed", self.root],
                                               capture_output=True).returncode, 0)
        self.assertFalse(list(self.root.iterdir()))

    def test_conflict_leaves_refs_and_index_for_review(self):
        repo = self.root / "repo"
        repo.mkdir()

        def git(*args):
            return subprocess.check_output(["git", "-c", "user.name=Test", "-c",
                "user.email=test@example.invalid", *args], cwd=repo, text=True).strip()

        git("init", "-q")
        for content in ("base", "patch", "conflict"):
            if content == "conflict":
                git("checkout", "-q", "--detach", "HEAD^")
            (repo / "file").write_text(content)
            git("add", "file")
            git("commit", "-qm", content)
            if content == "patch":
                patch = git("rev-parse", "HEAD")
        before = git("show-ref", "--head")
        result = subprocess.run(["bash", report.HERE / "apply.sh", patch], cwd=repo, capture_output=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual((self.root / "conflicts").read_text(), "file\n")
        self.assertEqual(git("show-ref", "--head"), before)
        self.assertTrue(git("ls-files", "-u"))
