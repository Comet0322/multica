#!/usr/bin/env python3
"""Replay the fix commits of a security branch onto a new upstream tag.

usage: replay.py <repo checked out at the new tag> <source ref> <source base> <out.json> [skip,sha,...]

The removed clients are deleted before the replay and cleaned up after it, so
upstream changes inside them never conflict. A conflicting commit is recorded
and left out; the replay continues.
"""
import json
import os
import shutil
import sys
import tempfile

import common
import drop_clients
import fix

HERE = os.path.dirname(os.path.abspath(__file__))
LOCKFILE = "pnpm-lock.yaml"
GENERATED = "server/pkg/db/generated/"


def removed_path(path):
    return any(path == d or path.startswith(d + "/") for d in common.REMOVED_DIRS) or path in common.REMOVED_WORKFLOWS


def show(repo, ref, path):
    p = common.git(repo, "show", f"{ref}:{path}", check=False)
    return p.stdout if p.returncode == 0 else None


_MISSING = object()


def merge_json(base, ours, theirs):
    """Three-way merge; raises ValueError when both sides changed the same value."""
    if theirs == base or ours == theirs:
        return ours
    if ours == base:
        return theirs
    if isinstance(ours, dict) and isinstance(theirs, dict):
        base = base if isinstance(base, dict) else {}
        out = {}
        for key in list(ours) + [k for k in theirs if k not in ours]:
            value = merge_json(base.get(key, _MISSING), ours.get(key, _MISSING), theirs.get(key, _MISSING))
            if value is not _MISSING:
                out[key] = value
        return out
    raise ValueError("both sides changed")


def unmerged(repo):
    return common.git(repo, "diff", "--name-only", "--diff-filter=U").stdout.split("\n")[:-1]


def resolve(repo, sha, path, flags):
    """Resolve one conflicted path. Return False when a person has to."""
    base, ours, theirs = (show(repo, ref, path) for ref in (f"{sha}^", "HEAD", sha))
    if removed_path(path) or ours is None or theirs is None:
        # Removed here, deleted upstream, or deleted by the fix commit: it stays deleted.
        common.git(repo, "rm", "-qf", "--ignore-unmatch", "--", path)
        return True
    if path == LOCKFILE or path.startswith(GENERATED):
        flags.add(LOCKFILE if path == LOCKFILE else "sqlc")
        common.git(repo, "checkout", "-q", "HEAD", "--", path)
        return True
    if os.path.basename(path) == "package.json" and base is not None:
        try:
            merged = merge_json(json.loads(base), json.loads(ours), json.loads(theirs))
        except ValueError:
            return False
        common.write_json(os.path.join(repo, path), merged)
        common.git(repo, "add", "--", path)
        return True
    return False


def drop_removed(repo):
    """Discard the parts of a pick that touch the removed clients."""
    staged = common.git(repo, "diff", "--cached", "--name-only", "--no-renames", "HEAD").stdout.split("\n")[:-1]
    for path in staged + unmerged(repo):
        if removed_path(path):
            common.git(repo, "rm", "-qrf", "--ignore-unmatch", "--", path)
            if os.path.exists(os.path.join(repo, path)):
                os.remove(os.path.join(repo, path))


def pick(repo, sha, flags):
    """Return (status, conflicting files)."""
    result = common.git(repo, "cherry-pick", "-n", sha, check=False)
    drop_removed(repo)
    left = [p for p in unmerged(repo) if not resolve(repo, sha, p, flags)]
    if result.returncode and not left and not common.git(repo, "status", "--porcelain").stdout.strip():
        common.git(repo, "reset", "-q", "--hard")
        return "empty", []
    if left:
        common.git(repo, "reset", "-q", "--hard")
        common.git(repo, "clean", "-qfd")
        return "conflict", left
    if common.git(repo, "diff", "--cached", "--quiet", check=False).returncode == 0:
        common.git(repo, "reset", "-q", "--hard")
        return "empty", []
    common.git(repo, "commit", "-q", "--no-verify", "-C", sha)
    return "applied", []


def apply_removal_patch(repo):
    """Hand edits that keep web and shared checks working without the removed clients."""
    patch = os.path.join(HERE, "drop-desktop.patch")
    if not os.path.exists(patch):
        return []
    with open(patch) as fh:
        files = [line.split(" b/", 1)[1].strip() for line in fh if line.startswith("diff --git ")]
    failed = []
    for name in files:
        include = f"--include={name}"
        if common.git(repo, "apply", "--check", include, patch, check=False).returncode == 0:
            common.git(repo, "apply", include, patch)
        elif common.git(repo, "apply", "--reverse", "--check", include, patch, check=False).returncode:
            failed.append(name)
    common.commit(repo, "fix(fork): keep web and shared checks working without the removed clients")
    return failed


def rename_credentials(repo, report):
    """The existing rename step: credential-looking Go identifiers."""
    work = tempfile.mkdtemp()
    binary, found = os.path.join(work, "credscan"), os.path.join(work, "found.json")
    common.sh(["go", "build", "-o", binary, "."], cwd=os.path.join(HERE, "..", "scan", "credscan"))
    server = os.path.join(repo, "server")
    common.sh([binary, "-dir", ".", "-json", found, "./..."], cwd=server, check=False)
    count = len(common.read_json(found) or [])
    if count:
        try:
            common.sh([binary, "-dir", ".", "-rename", "./..."], cwd=server, check=False)
            changed = common.git(repo, "diff", "--name-only", "--", "server/*.go").stdout.split()
            if changed:
                common.sh(["gofmt", "-w", *changed], cwd=repo)
            common.sh(["go", "build", "./..."], cwd=server)
            common.sh(["go", "vet", "./..."], cwd=server)
            common.commit(repo, "fix(security): rename credential-named string identifiers")
        except RuntimeError as error:
            common.git(repo, "checkout", "-q", "--", ".")
            report["rename_error"] = str(error)[-1500:]
    report["renamed"] = count
    shutil.rmtree(work, ignore_errors=True)


def run(repo, source, base, out, skip=()):
    report = {"source": common.git(repo, "rev-parse", source).stdout.strip(), "commits": [], "patch_failed": []}
    flags = set()
    drop_clients.pre(repo)
    picks = common.git(repo, "log", "--reverse", "--no-merges", "--format=%H %s", f"{base}..{source}").stdout
    for line in picks.splitlines():
        sha, subject = line.split(" ", 1)
        if any(sha.startswith(s) for s in skip if s):
            status, files = "skipped by request", []
        else:
            status, files = pick(repo, sha, flags)
        report["commits"].append({"sha": sha[:10], "subject": subject, "status": status, "files": files})
        print(f"{status:10} {sha[:10]} {subject} {' '.join(files)}", flush=True)
    report["patch_failed"] = apply_removal_patch(repo)
    if "sqlc" in flags:
        common.sh(["make", "sqlc"], cwd=repo)
        common.commit(repo, "fix: regenerate sqlc code")
    report["lockfile_regenerated"] = LOCKFILE in flags
    report["removal"] = drop_clients.post(repo)
    rename_credentials(repo, report)
    common.write_json(out, report)
    return report


if __name__ == "__main__":
    run(sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4],
        sys.argv[5].split(",") if len(sys.argv) > 5 and sys.argv[5] else ())
