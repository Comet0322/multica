"""Run real pnpm clients against a deterministic loopback registry and advisory feed."""
import base64
from datetime import datetime, timezone
import gzip
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import threading
import unittest
from unittest.mock import patch

import repair
import yaml


def package(version):
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w") as archive:
        data = json.dumps(dict(name="dry-leaf", version=version)).encode()
        entry = tarfile.TarInfo("package/package.json")
        entry.size = len(data)
        archive.addfile(entry, io.BytesIO(data))
    return gzip.compress(buf.getvalue(), mtime=0)


class Registry(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def respond(self, value):
        self.send_response(200)
        self.send_header("Content-Type", "application/octet-stream" if isinstance(value, bytes) else "application/json")
        self.end_headers()
        self.wfile.write(value if isinstance(value, bytes) else json.dumps(value).encode())

    def do_GET(self):
        if self.path.endswith(".tgz"):
            return self.respond(package("1.0.1"))
        versions = {}
        for v in ("1.0.0", "1.0.1"):
            digest = base64.b64encode(hashlib.sha512(package(v)).digest()).decode()
            versions[v] = dict(name="dry-leaf", version=v, dist=dict(
                integrity="sha512-" + digest, tarball=f"{self.server.url}/dry-leaf/-/dry-leaf-{v}.tgz"))
        if self.server.scenario == "downgrade":
            versions["1.0.0"]["dist"]["attestations"] = {
                "provenance": {"predicateType": "https://slsa.dev/provenance/v1"},
                "url": self.server.url + "/attestations"}
        self.respond({"name": "dry-leaf", "versions": versions, "dist-tags": {"latest": "1.0.1"},
                      "time": {"1.0.0": "2020-01-01T00:00:00Z", "1.0.1": "2021-01-01T00:00:00Z"}})

    def do_POST(self):
        body = self.rfile.read(int(self.headers["Content-Length"]))
        if body.startswith(b"\x1f\x8b"):
            body = gzip.decompress(body)
        self.server.audits += 1
        hit = b"1.0.0" in body or self.server.scenario == "uncleared"
        finding = {"module_name": "dry-leaf", "github_advisory_id": "GHSA-test-1234-abcd",
                   "patched_versions": ">=1.0.1", "findings": [{"version": "1.0.0"}]}
        self.respond({"metadata": {"totalDependencies": 1, "vulnerabilities": {"high": int(hit)}},
                      "advisories": {"1": finding} if hit else {}})


class Repairs(unittest.TestCase):
    def check(self, scenario):
        with tempfile.TemporaryDirectory() as path, ThreadingHTTPServer(("127.0.0.1", 0), Registry) as server:
            root = Path(path)
            server.url = f"http://127.0.0.1:{server.server_port}"
            server.scenario = scenario
            server.audits = 0
            threading.Thread(target=server.serve_forever, daemon=True).start()
            env = dict(os.environ, CI="true", npm_config_registry=server.url, NPM_CONFIG_REGISTRY=server.url,
                       XDG_CACHE_HOME=str(root / "cache"), npm_config_cache=str(root / "npm"))
            project = root / "project"
            project.mkdir()

            def run(*args):
                return subprocess.check_output(args, cwd=project, env=env, text=True).strip()

            try:
                run("git", "init", "-q")
                (project / "package.json").write_text(json.dumps({"name": "fixture", "private": True,
                    "packageManager": "pnpm@10.28.2", "dependencies": {"dry-leaf": "1.0.0" if scenario == "direct" else "catalog:"}}))
                (project / ".gitignore").write_text("node_modules/\n")
                (project / ".npmrc").write_text("min-release-age=7\n")
                workspace = project / "pnpm-workspace.yaml"
                workspace.write_text(f"packages: []\nregistry: {server.url}/\nminimumReleaseAge: 10080\n"
                                     "trustPolicy: no-downgrade\nblockExoticSubdeps: true\ncatalog:\n  dry-leaf: 1.0.0\n")
                run("pnpm", "install", "--ignore-scripts", "--lockfile-only", "--no-frozen-lockfile")
                workspace.write_text(workspace.read_text().replace("dry-leaf: 1.0.0", "dry-leaf: ^1.0.0"))
                if scenario == "direct":
                    manifest = project / "package.json"
                    data = json.loads(manifest.read_text())
                    data["dependencies"]["dry-leaf"] = "^1.0.0"
                    manifest.write_text(json.dumps(data))
                lock = project / "pnpm-lock.yaml"
                lock.write_text(lock.read_text().replace("specifier: 1.0.0", "specifier: ^1.0.0"))
                run("git", "add", ".")
                run("git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
                    "commit", "-qm", "base")
                before = run("git", "show-ref", "--head")
                out = root / "out"
                result = subprocess.run([sys.executable, "-I", repair.__file__, str(project), str(out)],
                                        env=env, capture_output=True, text=True, timeout=90)
                self.assertEqual(before, run("git", "show-ref", "--head"))
                self.assertFalse(run("git", "status", "--porcelain"))
                self.assertTrue((out / "repair.json").exists(), result.stderr)
                evidence = json.loads((out / "repair.json").read_text())
                if scenario in ("positive", "direct"):
                    self.assertEqual(result.returncode, 0, evidence)
                    self.assertEqual(server.audits, 2)
                    self.assertEqual(evidence["cleared"], ["GHSA-test-1234-abcd"])
                    self.assertEqual(evidence["remaining_ids"], 0)
                    self.assertTrue(evidence["frozen"])
                    self.assertEqual(run("git", "diff", "--name-only", "HEAD", evidence["candidate"]), "pnpm-lock.yaml")
                    self.assertIn("dry-leaf@1.0.1:", (out / "lockfile.patch").read_text())
                    self.assertTrue((out / "repair.bundle").is_file())
                else:
                    self.assertNotEqual(result.returncode, 0, evidence)
                    self.assertEqual(list(out.iterdir()), [out / "repair.json"])
                    self.assertEqual(evidence["phase"], "re-audit" if scenario == "uncleared" else
                                     "changed-resolution-policy", evidence)
                    self.assertIn("still present" if scenario == "uncleared" else "TRUST_DOWNGRADE",
                                  evidence["reason"])
            finally:
                server.shutdown()

    def test_real_pnpm_repairs_catalog(self):
        self.check("positive")

    def test_real_pnpm_repairs_plain_manifest(self):
        self.check("direct")

    def test_uncleared_advisory_discards_patch(self):
        self.check("uncleared")

    def test_provenance_downgrade_discards_patch(self):
        self.check("downgrade")

    def test_chart_transaction_restores_lock_and_catalog_on_audit_rejection(self):
        with tempfile.TemporaryDirectory() as temp:
            repo = Path(temp)
            repair.command(repo, "git", "init", "-q")
            files = ("pnpm-workspace.yaml", "pnpm-lock.yaml")
            for name in files:
                (repo / name).write_text("baseline\n")
            repair.command(repo, "git", "add", *files)
            repair.command(repo, "git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
                           "commit", "-qm", "base")
            before = repair.command(repo, "git", "rev-parse", "HEAD")

            def introduced(work, _root, evidence, _initial):
                for name in files:
                    (work / name).write_text("proposal\n")
                repair.command(work, "git", "add", *files)
                evidence["phase"] = "re-audit"
                raise repair.Blocked("new advisory after chart repair")

            evidence = {}
            initial = [{"github_advisory_id": "GHSA-test-1234-abcd"}]
            self.assertIs(repair.attempt(repo, repo, evidence, initial, introduced), initial)
            self.assertEqual(evidence, {"phase": "re-audit", "status": "rejected",
                                        "reason": "new advisory after chart repair"})
            self.assertEqual(repair.command(repo, "git", "rev-parse", "HEAD"), before)
            self.assertEqual(repair.command(repo, "git", "status", "--porcelain"), "")
            self.assertEqual([(repo / name).read_text() for name in files], ["baseline\n"] * 2)

    def test_chart_resolver_receives_both_pins_and_all_child_edges(self):
        integrity = "sha512-" + "A" * 86 + "=="
        resolution = {"integrity": integrity}
        graph = {
            "catalogs": {"default": {"recharts": {"specifier": "3.8.0", "version": "3.8.0"}}},
            "importers": {".": {"dependencies": {"recharts": {"specifier": "catalog:", "version": "3.8.0"}}}},
            "packages": {key: {"resolution": resolution} for key in ("recharts@3.8.0", "reselect@5.1.1", "consumer@1.0.0")},
            "snapshots": {"recharts@3.8.0": {"dependencies": {"reselect": "5.1.1"}},
                          "consumer@1.0.0": {"dependencies": {"reselect": "5.1.1"}},
                          "reselect@5.1.1": {}},
        }
        with tempfile.TemporaryDirectory() as temp:
            repo = Path(temp)
            (repo / "package.json").write_text("{}")
            (repo / "pnpm-workspace.yaml").write_text("catalog:\n  recharts: 3.8.0\n")
            lock = repo / "pnpm-lock.yaml"
            lock.write_text(yaml.safe_dump(graph))

            def run(_cwd, *args):
                if args[:2] == ("npm", "view"):
                    name, revision = args[2].split("@")
                    child = {"3.8.0": "5.1.1", "3.9.0": "5.2.0", "1.0.0": "^5.1.1"}.get(revision)
                    return json.dumps(dict(name=name, version=revision, time={revision: "2020-01-01T00:00:00Z"},
                                           dist=resolution, dependencies={"reselect": child} if child else {}))
                if args[:2] == ("git", "checkout-index"):
                    return ""
                self.assertEqual(args[:2], ("pnpm", "install"))
                projected = yaml.safe_load(lock.read_text())
                self.assertNotIn("reselect@5.1.1", projected["packages"])
                self.assertEqual(projected["snapshots"]["recharts@3.9.0"]["dependencies"]["reselect"], "5.2.0")
                self.assertEqual(projected["snapshots"]["consumer@1.0.0"]["dependencies"]["reselect"], "5.2.0")
                self.assertEqual(yaml.safe_load((repo / "pnpm-workspace.yaml").read_text()),
                                 {"catalog": {"recharts": "3.9.0"}})
                raise repair.Blocked("resolver checkpoint")

            with patch.object(repair, "command", side_effect=run):
                with self.assertRaisesRegex(repair.Blocked, "resolver checkpoint"):
                    repair.repair_charts(repo, repo, {}, [])

    def test_rejects_incompatible_ranges(self):
        for constraint in ("^1.0.0", "~1.0.0", "1.x", "1.0.0"):
            with self.assertRaises(repair.Blocked):
                repair.select({"lib": {"specifier": constraint, "version": "1.0.0"}},
                              [{"module_name": "lib", "github_advisory_id": "GHSA-test-1234-abcd",
                                "findings": [{"version": "1.0.0"}], "patched_versions": ">=2.0.0"}])

    def test_age_and_deprecation(self):
        data = {"name": "lib", "version": "1.0.1", "time": {"1.0.1": datetime.now(timezone.utc).isoformat()}}
        evidence = {}
        with self.assertRaisesRegex(repair.Blocked, "too young"):
            repair.check_metadata(data, "lib", "1.0.1", evidence)
        self.assertIn("eligible_at", evidence)
        with self.assertRaisesRegex(repair.Blocked, "deprecated"):
            repair.check_metadata(dict(data, deprecated="withdrawn"), "lib", "1.0.1", evidence)

    def test_project_only_verified_record_and_compatible_peer_edges(self):
        leaf = {"resolution": {"integrity": "before"}}
        peer = {"peerDependencies": {"lib": ">= 1.0.0"}}
        lock = {"packages": {"lib@1.0.0": leaf, "consumer@2.0.0": peer},
                "catalogs": {"default": {"lib": {"specifier": "^1.0.0", "version": "1.0.0"}}},
                "importers": {".": {"dependencies": {"lib": {"specifier": "catalog:", "version": "1.0.0"}}}},
                "snapshots": {"lib@1.0.0": {}, "consumer@2.0.0(lib@1.0.0)": {"dependencies": {"lib": "1.0.0"}}}}
        resolved = {"resolution": {"integrity": "after"}}
        result = repair.project_lock(lock, "lib", "1.0.0", "1.1.0", resolved)
        self.assertEqual(result["snapshots"]["consumer@2.0.0(lib@1.1.0)"]["dependencies"]["lib"], "1.1.0")
        self.assertEqual(result["packages"]["lib@1.1.0"], resolved)
        self.assertEqual(leaf["resolution"]["integrity"], "before")
        with self.assertRaisesRegex(repair.Blocked, "metadata changed"):
            repair.project_lock(lock, "lib", "1.0.0", "1.1.0", dict(resolved, hasBin=True))
        peer["peerDependencies"]["lib"] = "<1.1.0"
        with self.assertRaisesRegex(repair.Blocked, "peer constraint"):
            repair.project_lock(lock, "lib", "1.0.0", "1.1.0", resolved)
