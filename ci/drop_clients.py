#!/usr/bin/env python3
"""Remove the native mobile and desktop clients from a checkout.

usage: drop_clients.py pre|post <repo>

pre   delete the two app directories and their dedicated workflows. Run before
      replaying the fix commits, so upstream changes inside them never conflict.
post  remove root scripts, overrides, patches, catalog entries and release-age
      exclusions that only the removed apps needed, then relock. Run after the replay.
"""
import json
import os
import re
import shutil
import sys

import yaml

import common
import fix


def pre(repo):
    for path in common.REMOVED_DIRS + common.REMOVED_WORKFLOWS:
        common.git(repo, "rm", "-rqf", "--ignore-unmatch", "--", path)
        shutil.rmtree(os.path.join(repo, path), ignore_errors=True)
    return common.commit(repo, "chore: remove the native mobile and desktop clients")


def relock(repo):
    fix.relock(repo, {}, [])


def locked(repo):
    """Names and name@version pairs present in the lockfile."""
    with open(os.path.join(repo, "pnpm-lock.yaml")) as fh:
        lock = yaml.safe_load(fh)
    pairs = set(lock.get("packages") or {})
    return {p.rsplit("@", 1)[0] for p in pairs}, pairs


def selector_names(key):
    """Package names an override key depends on: "parent@1>child@2" -> ["parent", "child"]."""
    parts = re.split(r"(?<=[^ <=|@])>(?=[^=\s])", key)
    return [re.sub(r"(?<=.)@.*$", "", p) for p in parts]


def manifests(repo):
    out = [os.path.join(repo, "package.json")]
    for base in ("apps", "packages"):
        root = os.path.join(repo, base)
        for name in sorted(os.listdir(root)):
            path = os.path.join(root, name, "package.json")
            if os.path.exists(path):
                out.append(path)
    return out


def prune_yaml_block(text, block, drop):
    """Delete `  key: value` or `  - value` lines (and their comments) from a top-level YAML block."""
    out, current, comments = [], None, []
    for line in text.split("\n"):
        if re.match(r"^\S", line) and not line.startswith("#"):
            current = line.split(":")[0]
        if current == block and line.startswith("  "):
            if line.lstrip().startswith("#"):
                comments.append(line)
                continue
            name = line.strip().lstrip("- ").split(": ")[0].strip("'\"")
            if name in drop:
                comments = []
                continue
        out += comments
        comments = []
        out.append(line)
    return "\n".join(out + comments)


def post(repo):
    manifest = os.path.join(repo, "package.json")
    data = common.read_json(manifest)
    removed = re.compile(r"@multica/(desktop|mobile)\b")
    data["scripts"] = {k: v for k, v in data.get("scripts", {}).items() if not removed.search(v)}
    common.write_json(manifest, data)

    before_names, before_pairs = locked(repo)
    relock(repo)
    names, pairs = locked(repo)
    gone_names = before_names - names
    gone_pairs = before_pairs - pairs

    data = common.read_json(manifest)
    pnpm = data.get("pnpm", {})
    pnpm["overrides"] = {k: v for k, v in pnpm.get("overrides", {}).items()
                         if not set(selector_names(k)) & gone_names}
    if "onlyBuiltDependencies" in pnpm:
        pnpm["onlyBuiltDependencies"] = [n for n in pnpm["onlyBuiltDependencies"] if n not in gone_names]
    for key, path in list(pnpm.get("patchedDependencies", {}).items()):
        if key in gone_pairs:
            del pnpm["patchedDependencies"][key]
            if os.path.exists(os.path.join(repo, path)):
                os.remove(os.path.join(repo, path))
    common.write_json(manifest, data)

    workspace = os.path.join(repo, "pnpm-workspace.yaml")
    with open(workspace) as fh:
        text = fh.read()
    settings = yaml.safe_load(text)
    used = set()
    for path in manifests(repo):
        pkg = common.read_json(path)
        for section in ("dependencies", "devDependencies", "peerDependencies", "optionalDependencies"):
            used |= {n for n, spec in pkg.get(section, {}).items() if spec == "catalog:"}
    used |= {selector_names(k)[-1] for k, v in pnpm.get("overrides", {}).items() if v == "catalog:"}
    text = prune_yaml_block(text, "catalog", set(settings.get("catalog", {})) - used)
    text = prune_yaml_block(text, "minimumReleaseAgeExclude",
                            set(settings.get("minimumReleaseAgeExclude") or []) & gone_pairs)
    with open(workspace, "w") as fh:
        fh.write(text)
    relock(repo)
    changed = common.commit(repo, "chore: drop dependencies only the removed clients needed")
    return {"changed": changed, "packages_removed": len(gone_pairs)}


if __name__ == "__main__":
    mode, repo = sys.argv[1], sys.argv[2]
    print(json.dumps(pre(repo) if mode == "pre" else post(repo)))
