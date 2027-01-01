#!/usr/bin/env python3
"""The stages around verification.

  pipeline.py prepare <workdir> [--target vX.Y.Z] [--source REF] [--skip sha,sha]
      clone, replay the fix commits, auto-upgrade, write <workdir>/candidate/
  pipeline.py load <candidate-dir> <repo>
      recreate the candidate checkout from the bundle
  pipeline.py settle <candidate-dir> <repo> <results-dir> <out-dir>
      apply the demotions the verification legs asked for
"""
import argparse
import glob
import os
import re
import shutil
import sys

import common
import fix
import replay
import verify

HERE = os.path.dirname(os.path.abspath(__file__))
UPSTREAM = os.environ.get("UPSTREAM_URL", "https://github.com/multica-ai/multica.git")
FORK = os.environ.get("FORK_URL", "https://github.com/Comet0322/multica.git")
SECURITY_BRANCH = re.compile(r"^security/(v\d+\.\d+\.\d+)$")


def target_file():
    """The target file: a version on the first line, then optional source= and skip= lines."""
    values = {}
    with open(os.path.join(HERE, "..", "target")) as fh:
        for line in (l.strip() for l in fh):
            if not line or line.startswith("#"):
                continue
            key, sep, value = line.partition("=")
            values[key if sep else "target"] = value if sep else key
    return values


def save(repo, out, tag, extra):
    os.makedirs(out, exist_ok=True)
    common.git(repo, "branch", "-qf", "candidate", "HEAD")
    common.git(repo, "bundle", "create", "-q", os.path.abspath(os.path.join(out, "candidate.bundle")), f"{tag}..candidate")
    meta = {"target": tag, "sha": common.git(repo, "rev-parse", "HEAD").stdout.strip(), **extra}
    common.write_json(os.path.join(out, "meta.json"), meta)
    return meta


def prepare(args):
    values = target_file()
    target = args.target or values.get("target")
    if not target or not re.match(r"^v\d+\.\d+\.\d+$", target):
        raise SystemExit(f"target must look like v1.2.3, got {target!r}")
    source = args.source or values.get("source")
    skip = [s for s in (args.skip or values.get("skip") or "").split(",") if s]
    work = os.path.abspath(args.workdir)
    repo, out = os.path.join(work, "repo"), os.path.join(work, "candidate")
    os.makedirs(out, exist_ok=True)
    common.sh(["git", "clone", "-q", "--no-checkout", UPSTREAM, repo])
    common.git(repo, "fetch", "-q", "--no-tags", FORK, "+refs/heads/security/*:refs/remotes/fork/security/*")
    branches = common.git(repo, "for-each-ref", "--format=%(refname)", "refs/remotes/fork/").stdout.split()
    branches = [b.removeprefix("refs/remotes/fork/") for b in branches]
    if not source:
        source = max((b for b in branches if SECURITY_BRANCH.match(b)),
                     key=lambda b: common.version_key(SECURITY_BRANCH.match(b).group(1)))
    ref = f"refs/remotes/fork/{source}" if source in branches else source
    named = SECURITY_BRANCH.match(source)
    base = named.group(1) if named else common.git(repo, "describe", "--tags", "--abbrev=0", "--match", "v*", ref).stdout.strip()
    common.git(repo, "checkout", "-q", "--detach", target)
    meta = {"source": source, "source_base": base, "skip": skip}
    report = replay.run(repo, ref, base, os.path.join(out, "replay.json"), skip)
    save(repo, out, target, meta)  # keep the replay even if upgrading fails
    # The upgrade scans need the declared package manager on PATH.
    fix.run(repo, os.path.join(out, "plan.json"))
    meta = save(repo, out, target, meta)
    print(f"candidate {meta['sha']} ({len(report['commits'])} commits replayed)")


def load(candidate, repo):
    meta = common.read_json(os.path.join(candidate, "meta.json"))
    common.sh(["git", "clone", "-q", "--no-checkout", UPSTREAM, repo])
    common.git(repo, "fetch", "-q", os.path.abspath(os.path.join(candidate, "candidate.bundle")), "candidate")
    common.git(repo, "checkout", "-q", "--detach", meta["sha"])


def settle(candidate, repo, results, out):
    meta = common.read_json(os.path.join(candidate, "meta.json"))
    plan = common.read_json(os.path.join(candidate, "plan.json"))
    demote, culprits = {}, []
    for path in sorted(glob.glob(os.path.join(results, "**", "verify-*.json"), recursive=True)):
        result = common.read_json(path)
        culprits += [{**c, "leg": result["leg"]} for c in result["culprits"]]
        for op, choice in result["demote"].items():
            current = demote.get(op, 0)
            demote[op] = "drop" if "drop" in (choice, current) else max(choice, current)
    plan["culprits"] = culprits
    for op in plan["ops"]:
        if op["id"] in demote:
            op["chosen"] = demote[op["id"]]
    if demote:
        verify.build(repo, plan)
        os.makedirs(out, exist_ok=True)
        shutil.copy(os.path.join(candidate, "replay.json"), out)
        common.write_json(os.path.join(out, "plan.json"), plan)
        save(repo, out, meta["target"], {k: meta[k] for k in ("source", "source_base", "skip")})
    print(f"demoted: {demote}" if demote else "nothing to change")
    output = os.environ.get("GITHUB_OUTPUT")
    if output:
        with open(output, "a") as fh:
            fh.write(f"changed={'true' if demote else 'false'}\n")


def main():
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="command", required=True)
    p = sub.add_parser("prepare")
    p.add_argument("workdir")
    p.add_argument("--target")
    p.add_argument("--source")
    p.add_argument("--skip")
    p = sub.add_parser("load")
    p.add_argument("candidate")
    p.add_argument("repo")
    p = sub.add_parser("settle")
    for name in ("candidate", "repo", "results", "out"):
        p.add_argument(name)
    args = parser.parse_args()
    if args.command == "prepare":
        prepare(args)
    elif args.command == "load":
        load(args.candidate, args.repo)
    else:
        settle(args.candidate, args.repo, args.results, args.out)


if __name__ == "__main__":
    main()
