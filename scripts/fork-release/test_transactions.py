from pathlib import Path
import tempfile
from unittest import TestCase, mock

import check_builder
import dependency_delta
import go_repair
import repair


class Transactions(TestCase):
    def test_transitive_lock_projection(self):
        before = {"packages": {"leaf@1.0.0": {"resolution": {"integrity": "old"}}, "parent@2.0.0": {}},
                  "snapshots": {"leaf@1.0.0": {}, "parent@2.0.0": {"dependencies": {"leaf": "1.0.0"}}},
                  "importers": {".": {"dependencies": {"parent": {"specifier": "^2.0.0", "version": "2.0.0"}}}}}
        resolved = {"resolution": {"integrity": "new"}}
        with self.assertRaises(repair.Blocked):
            repair.project_lock(before, "leaf", "1.0.0", "1.0.1", resolved)
        repaired = repair.project_lock(before, "leaf", "1.0.0", "1.0.1", resolved,
                                       {("parent@2.0.0", "dependencies"): "^1.0.0"})
        self.assertEqual(repaired["snapshots"]["parent@2.0.0"]["dependencies"], {"leaf": "1.0.1"})
        self.assertEqual(repaired["importers"], before["importers"])

    def test_failed_transaction_rolls_back_and_later_transactions_continue(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            def advisory(name, number):
                return {"module_name": name, "github_advisory_id": f"GHSA-abcd-efgh-000{number}",
                        "findings": [{"version": "1.0.0"}], "patched_versions": ">=1.0.1"}

            rows = [advisory(name, i) for i, name in enumerate(("alpha", "beta", "gamma"))]
            revisions = iter(["baseline", "baseline", "baseline", "after-beta", "after-gamma"])

            def command(cwd, *args, **opts):
                if args == ("git", "rev-parse", "HEAD"):
                    return next(revisions)
                if args[:2] == ("pnpm", "-v"):
                    return "10.28.2"
                if args[:2] == ("pnpm", "audit"):
                    return rows
                if args[:3] == ("git", "bundle", "create"):
                    args[3].write_bytes(b"fixture")
                return ""

            def update(work, path, result, name, current):
                if name == "alpha":
                    raise repair.Blocked("re-audit incomplete")
                return [item for item in current if item["module_name"] != name]

            with mock.patch.object(repair, "command", side_effect=command) as run, mock.patch.object(repair, "update", side_effect=update):
                evidence = repair.propose(root, root / "output")
            self.assertEqual([row["status"] for row in evidence["transactions"]], ["rejected", "applied", "applied"])
            self.assertEqual(evidence["candidate"], "after-gamma")
            self.assertEqual(evidence["cleared"], [item["github_advisory_id"] for item in rows[1:]])
            self.assertTrue(any(call.args[1:] == ("git", "reset", "--hard", "baseline") for call in run.call_args_list))

    def test_go_selects_highest_minimum_and_rejects_a_new_major(self):
        rows = [("GO-2026-1", "v1.26.9", "go1.26.10"), ("GO-2026-2", "v1.26.9", "v1.26.11")]
        self.assertEqual(go_repair.select("stdlib", rows), ("v1.26.9", "go1.26.11"))
        self.assertEqual(go_repair.select("example.org/module", [("GO-2026-1", "v0.4.5", "v0.4.7")]),
                         ("v0.4.5", "v0.4.7"))
        with self.assertRaisesRegex(repair.Blocked, "incompatible Go fix"):
            go_repair.select("example.org/module", [("GO-2026-1", "v1.4.5", "v2.0.0")])

    def test_go_reaudit_checks_paths_when_one_id_affects_multiple_modules(self):
        advisory = "GO-2026-7051"
        before = {"stdlib": [(advisory, "v1.26.11", "v1.26.12")],
                  "golang.org/x/net": [(advisory, "v0.62.0", "v0.64.0")]}
        after = {"golang.org/x/net": before["golang.org/x/net"]}
        go_repair.verify_scope(before, after, "stdlib", [advisory])
        with self.assertRaisesRegex(repair.Blocked, "still present"):
            go_repair.verify_scope(before, before, "stdlib", [advisory])
        with self.assertRaisesRegex(repair.Blocked, "new Go advisory path"):
            go_repair.verify_scope(before, {"example.org/new": after["golang.org/x/net"]}, "stdlib", [advisory])

    def test_builder_repair_changes_only_patch_and_pins_digest(self):
        old = "FROM golang:1.27.4-alpine AS builder\nRUN go build ./...\n"
        new = old.replace("1.27.4-alpine", "1.27.5-alpine@sha256:" + "a" * 64)
        check_builder.verify(old, new)
        for invalid in (new.replace("1.27.5", "1.28.0"), new.replace("go build", "go test")):
            with self.assertRaises(repair.Blocked):
                check_builder.verify(old, invalid)

    def test_aliases_count_once_and_live_alias_prevents_cleared_claim(self):
        groups = [["GHSA-abcd-efgh-abcd", "CVE-2026-1234"]]
        rows = [{"removed": ["GHSA-abcd-efgh-abcd"], "after": []}, {"removed": ["CVE-2026-1234"], "after": []}]
        self.assertEqual(len(dependency_delta.coalesce(rows, groups)), 1)
        rows[1]["after"] = ["CVE-2026-1234"]
        self.assertEqual(dependency_delta.coalesce(rows, groups), [])
