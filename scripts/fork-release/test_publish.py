import hashlib
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

import publish


class Publisher(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.remote = self.root / "remote.git"
        self.source = self.root / "src"
        self.source.mkdir()
        self.git("init", "-q")
        self.git("init", "-q", "--bare", self.remote)
        self.git("commit", "-qm", "base", "--allow-empty")
        self.git("tag", "v1.2.3")
        self.base = self.git("rev-parse", "HEAD")
        self.git("commit", "-qm", "candidate", "--allow-empty")
        self.sha = self.git("rev-parse", "HEAD")
        self.spec = {"tag": "v1.2.3", "candidate": self.sha, "base": self.base, "files": 0}
        self.bundle = self.root / "candidate-1/candidate.bundle"
        self.bundle.parent.mkdir()
        self.git("bundle", "create", self.bundle, "HEAD", "^" + self.base)
        self.branch = "refs/heads/security/v1.2.3"
        self.tag = "refs/tags/fork/v1.2.3"

    def git(self, *args):
        return subprocess.check_output(["git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
                                        "-c", "commit.gpgsign=false", *args], cwd=self.source, text=True).strip()

    def release(self):
        publish.publish(self.bundle, self.spec, self.source, self.remote)

    def test_atomic_publish_and_retry(self):
        self.release()
        refs = self.git("ls-remote", self.remote)
        self.assertIn(self.sha + "\t" + self.branch, refs)
        self.assertIn(self.sha + "\t" + self.tag + "^{}", refs)
        self.assertEqual(self.git("-C", self.remote, "cat-file", "-t", self.tag), "tag")
        with self.assertRaisesRegex(ValueError, "already exists"):
            self.release()
        self.assertEqual(self.git("ls-remote", self.remote), refs)

    def test_existing_ref_blocks_both_even_for_fast_forward(self):
        for name in (self.branch, self.tag):
            with self.subTest(ref=name):
                self.git("push", "-q", self.remote, f"{self.base}:{name}")
                before = self.git("ls-remote", self.remote)
                with self.assertRaisesRegex(ValueError, "already exists"):
                    self.release()
                self.assertEqual(before, self.git("ls-remote", self.remote))
                self.git("-C", self.remote, "update-ref", "-d", name)

    def hook(self, name, script):
        path = self.remote / "hooks" / name
        path.write_text("#!/bin/sh\n" + script)
        path.chmod(0o700)

    def test_server_rejects_one_ref_atomically(self):
        self.hook("update", 'case "$1" in refs/tags/*) exit 1;; esac\n')
        with self.assertRaises(subprocess.CalledProcessError):
            self.release()
        self.assertEqual(self.git("ls-remote", self.remote), "")

    def test_readback_detects_remote_drift_without_repair(self):
        self.hook("post-receive", f"git update-ref {self.branch} {self.base}\n")
        with self.assertRaisesRegex(ValueError, "readback mismatch"):
            self.release()
        self.assertEqual(self.git("-C", self.remote, "rev-parse", self.branch), self.base)

    def test_wrong_bundle_head(self):
        self.spec["candidate"] = self.base
        with self.assertRaisesRegex(ValueError, "bundle head"):
            self.release()
        self.assertEqual(self.git("ls-remote", self.remote), "")

    def test_gate_binding(self):
        digest = hashlib.sha256(self.bundle.read_bytes()).hexdigest()
        for stage in publish.STAGES:
            directory = self.root / f"gate-{stage}-1"
            directory.mkdir()
            (directory / "gate.txt").write_text(
                f"tag=v1.2.3\ncandidate={self.sha}\nstage={stage}\nfiles=0\ncontroller={self.base}\n"
                f"run=123\nattempt=1\n{digest}  candidate.bundle\nexit=0\n")
        scan = {"candidate": self.sha, "blocked": [], "excluded": ["gitleaks"],
                "scanners": {name: {"blocked": 0, "findings": 0} for name in publish.SCANNERS}}
        report = self.root / "gate-scan-1/scan.json"
        report.write_text(json.dumps(scan))

        def verify():
            return publish.validate(self.root, self.spec, self.base, "123", "1")

        self.assertEqual(verify(), self.bundle.resolve())
        for key, value in (("blocked", ["semgrep"]), ("candidate", self.base), ("scanners", {}), ("excluded", [])):
            report.write_text(json.dumps({**scan, key: value}))
            with self.assertRaises(ValueError):
                verify()
        scanners = {name: value for name, value in scan["scanners"].items() if name != "govulncheck-builder"}
        report.write_text(json.dumps({**scan, "scanners": scanners}))
        with self.assertRaisesRegex(ValueError, "Scan coverage"):
            verify()
        report.write_text(json.dumps(scan))
        gate = self.root / "gate-policy-1/gate.txt"
        clean = gate.read_text()
        for bad in ("exit=1", "attempt=2", "run=124", "controller=" + self.sha, "candidate=" + self.base):
            key = bad.split("=")[0]
            gate.write_text("\n".join(bad if line.startswith(key + "=") else line for line in clean.splitlines()))
            with self.assertRaises(ValueError):
                verify()
        gate.write_text(clean)
        original = self.bundle.read_bytes()
        self.bundle.write_bytes(b"wrong bundle")
        with self.assertRaisesRegex(ValueError, "checksum"):
            verify()
        self.bundle.write_bytes(original)
        gate.unlink()
        with self.assertRaises(FileNotFoundError):
            verify()

    def test_publish_requires_protected_dispatch(self):
        env = dict(GITHUB_REPOSITORY=publish.REPO, GITHUB_EVENT_NAME="workflow_dispatch",
                   GITHUB_REF=publish.MAIN, GITHUB_REF_PROTECTED="true", VERIFY_RESULT="success",
                   GITHUB_WORKFLOW_REF=f"{publish.REPO}/.github/workflows/fork-acceptance.yml@{publish.MAIN}",
                   PUBLISH="true", RELEASE_TAG="v1.2.3")
        publish.trusted(env, "v1.2.3")
        for key, value in dict(GITHUB_REF="refs/heads/Comet0322/multica-fork-actions",
                               GITHUB_REF_PROTECTED="false", GITHUB_EVENT_NAME="push", PUBLISH="false",
                               VERIFY_RESULT="failure", GITHUB_WORKFLOW_REF="other").items():
            with self.assertRaises(ValueError):
                publish.trusted({**env, key: value}, "v1.2.3")
