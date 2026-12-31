"""Propose one compatible catalog update in a disposable checkout, without changing release refs."""
from datetime import datetime, timedelta, timezone
import copy
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

import yaml


class Blocked(Exception):
    pass


def require(condition, reason):
    if not condition:
        raise Blocked(reason)


def version(text):
    require(re.fullmatch(r"[1-9]\d*\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)", text), "unsupported semver")
    return tuple(map(int, text.split(".")))


def select(catalog, advisories):
    # Each name is considered once. Do not interpret a transitive hit as a
    # direct dependency or guess which arm of a compound range is safe.
    for name in sorted(catalog):
        if not re.fullmatch("[a-z][a-z0-9-]*", name):
            continue
        hits = [a for a in advisories if a["module_name"] == name]
        if not hits:
            continue
        spec = catalog[name]["specifier"]
        current = catalog[name]["version"]
        require(spec[:1] in ("^", "~"), "review catalog constraint")
        lower, old = version(spec[1:]), version(current)
        ids, fixes = set(), []
        for hit in hits:
            ghsa = hit["github_advisory_id"]
            require(re.fullmatch(r"GHSA-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4}", ghsa), "unknown advisory ID")
            require(hit["findings"] and all(f["version"] == current for f in hit["findings"]),
                    "multiple installed versions require review")
            minimum = hit["patched_versions"]
            require(minimum.startswith(">="), "ambiguous fixed range")
            fixes.append(version(minimum[2:]))
            ids.add(ghsa)
        fixed = max(fixes)
        width = 1 if spec.startswith("^") else 2
        require(lower <= old < fixed and lower[:width] == fixed[:width], "incompatible fix")
        return name, current, ".".join(map(str, fixed)), sorted(ids)
    raise Blocked("no supported direct catalog advisory")


def check_metadata(metadata, name, target, evidence):
    require(metadata["name"] == name and metadata["version"] == target, "registry version mismatch")
    require(not metadata.get("deprecated"), "deprecated fixed version")
    released = datetime.fromisoformat(metadata["time"][target].replace("Z", "+00:00"))
    eligible = released + timedelta(days=7)
    evidence["eligible_at"] = eligible.isoformat()
    require(eligible <= datetime.now(timezone.utc), "release too young")
    integrity = metadata["dist"]["integrity"]
    require(re.fullmatch(r"sha512-[A-Za-z0-9+/]{86}==", integrity), "missing registry integrity")
    return integrity


def command(cwd, *args, audit=False):
    p = subprocess.run(args, cwd=cwd, capture_output=True, text=True, timeout=360)
    if p.returncode and not (audit and p.returncode == 1):
        if re.search(r"trust\s+downgrade", p.stdout + p.stderr, re.I):
            raise Blocked("ERR_PNPM_TRUST_DOWNGRADE")
        codes = re.findall(r"ERR_PNPM_[A-Z_]+", p.stdout + p.stderr)
        raise Blocked(codes[0] if codes else f"{args[0]} exit {p.returncode}")
    if not audit:
        return p.stdout.strip()
    data = json.loads(p.stdout)
    require(data["metadata"]["totalDependencies"] > 0 and not data.get("error")
            and isinstance(data["advisories"], dict) and bool(p.returncode) == bool(data["advisories"]),
            "incomplete audit")
    return list(data["advisories"].values())


def verify_target(probe, config, npmrc, name, target, integrity):
    # Check the changed resolution separately. The independent full-lock gate
    # must still evaluate every entry, including pre-existing policy failures.
    require(config["minimumReleaseAge"] == 10080 and config["trustPolicy"] == "no-downgrade"
            and config["blockExoticSubdeps"] is True and "minimumReleaseAgeExclude" not in config
            and config.get("trustPolicyExclude", []) in ([], ["@expo/config-plugins@57.0.10"])
            and "min-release-age=7" in npmrc.splitlines(), "unexpected supply-chain policy")
    probe.mkdir()
    (probe / "package.json").write_text(json.dumps({"private": True, "dependencies": {name: target}}))
    policy = {key: config[key] for key in ("minimumReleaseAge", "trustPolicy", "trustPolicyExclude",
              "blockExoticSubdeps", "registry") if key in config}
    (probe / "pnpm-workspace.yaml").write_text(yaml.safe_dump(dict(policy, packages=[], autoInstallPeers=False)))
    (probe / ".npmrc").write_text(npmrc)
    require(command(probe, "pnpm", "-v") == "12.9.1", "unexpected policy tool")
    for mode in ("--no-frozen-lockfile", "--frozen-lockfile"):
        command(probe, "pnpm", "install", mode, "--ignore-scripts", "--lockfile-only", "--no-trust-lockfile")
    packages = yaml.safe_load((probe / "pnpm-lock.yaml").read_text())["packages"]
    key = name + "@" + target
    require(set(packages) == {key} and packages[key]["resolution"] == {"integrity": integrity},
            "policy probe must resolve exactly the verified package")
    return packages[key]


def project_lock(original, name, old, target, resolved):
    # Project only the record pnpm just resolved. A broad catalog re-resolution
    # can also change or re-evaluate unrelated workspaces and their dependencies.
    before = copy.deepcopy(original)
    old_key, new_key = name + "@" + old, name + "@" + target
    require([key for key in before["packages"] if key.startswith(name + "@")] == [old_key],
            "multiple package resolutions require review")
    record = before["packages"][old_key]
    require(set(record["resolution"]) == {"integrity"}, "unsupported package source")
    record["resolution"] = resolved["resolution"]
    require(record == resolved, "metadata changed beyond the resolution")
    before["catalogs"]["default"][name]["version"] = target
    imports = 0
    for importer in before["importers"].values():
        for section in ("dependencies", "devDependencies"):
            if name in importer.get(section, {}):
                entry = importer[section][name]
                require(entry["specifier"] == "catalog:" and entry["version"].split("(")[0] == old,
                        "ambiguous direct constraint")
                entry["version"] = target + entry["version"][len(old):]
                imports += 1
    require(imports > 0, "no catalog importer")
    for owner, snapshot in before["snapshots"].items():
        deps = snapshot.get("dependencies", {})
        if name in deps:
            peers = before["packages"][owner.split("(")[0]].get("peerDependencies", {})
            require(name in peers and deps[name].split("(")[0] == old, "unsupported transitive edge")
            minimum = re.fullmatch(r">=\s*(\d+\.\d+\.\d+)", peers[name])
            require(minimum and version(minimum[1]) <= version(target), "review peer constraint")
            deps[name] = target + deps[name][len(old):]

    # Snapshot keys carry peer versions inside parentheses. Do not perform
    # a global text replacement in unrelated package names or metadata.
    def reference(text):
        if text == old_key or text.startswith(old_key + "("):
            text = new_key + text[len(old_key):]
        return re.sub(r"\(" + re.escape(old_key) + r"(?=[()])", "(" + new_key, text)

    def rewrite(value):
        if isinstance(value, dict):
            result = {reference(k): rewrite(v) for k, v in value.items()}
            require(len(result) == len(value), "peer resolution collision")
            return result
        if isinstance(value, str):
            return reference(value)
        return value

    for section in ("importers", "packages", "snapshots"):
        before[section] = rewrite(before[section])
    return before


def update(repo, root, evidence):
    manifest = repo / "pnpm-workspace.yaml"
    lock = repo / "pnpm-lock.yaml"
    original = manifest.read_text()
    config = yaml.safe_load(original)
    before = yaml.safe_load(lock.read_text())
    require(command(repo, "pnpm", "-v") == "10.28.2", "unexpected project pnpm")
    evidence["phase"] = "audit"
    initial = command(repo, "pnpm", "audit", "--json", audit=True)
    name, old, target, ids = select(before["catalogs"]["default"], initial)
    spec = config["catalog"][name]
    require(spec == before["catalogs"]["default"][name]["specifier"], "catalog mismatch")
    evidence.update(package=name, previous=old, fixed=target, advisories=ids, constraint=spec)
    evidence["phase"] = "metadata"
    metadata = json.loads(command(repo, "npm", "view", name + "@" + target, "--json"))
    integrity = check_metadata(metadata, name, target, evidence)
    evidence["phase"] = "changed-resolution-policy"
    resolved = verify_target(root / "probe", config, (repo / ".npmrc").read_text(), name, target, integrity)
    evidence["phase"] = "regenerate"
    expected = project_lock(before, name, old, target, resolved)
    lock.write_text(yaml.safe_dump(expected, sort_keys=False, width=100000))
    command(repo, "pnpm", "install", "--lockfile-only", "--ignore-scripts", "--no-frozen-lockfile")
    require(yaml.safe_load(lock.read_text()) == expected, "unexpected lockfile changes")
    evidence["phase"] = "frozen-install"
    command(repo, "pnpm", "install", "--ignore-scripts", "--frozen-lockfile")
    evidence["phase"] = "re-audit"
    remaining = command(repo, "pnpm", "audit", "--json", audit=True)
    outstanding = {a["github_advisory_id"] for a in remaining}
    require(not set(ids).intersection(outstanding) and not any(a["module_name"] == name for a in remaining),
            "target advisory still present")
    require(outstanding <= {a["github_advisory_id"] for a in initial}, "new advisory after update")
    require(command(repo, "git", "status", "--porcelain") == "M pnpm-lock.yaml", "unexpected tracked changes")
    evidence.update(frozen=True, changed_resolution_policy="passed", cleared=ids,
                    before_ids=len({a["github_advisory_id"] for a in initial}),
                    remaining_ids=len(outstanding), phase="commit")
    diff = command(repo, "git", "diff", "--", "pnpm-lock.yaml")
    command(repo, "git", "commit", "-qm", f"fix(deps): update {name} to {target} ({', '.join(ids)})",
            "--", "pnpm-lock.yaml")
    return diff


def propose(repo, output):
    output.mkdir()
    base = command(repo, "git", "rev-parse", "HEAD")
    evidence = {"baseline": base, "phase": "checkout", "status": "blocked"}
    try:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            work = root / "proposal"
            command(repo, "git", "worktree", "add", "-q", "--detach", work, base)
            try:
                diff = update(work, root, evidence)
                candidate = command(work, "git", "rev-parse", "HEAD")
                command(work, "git", "bundle", "create", root / "repair.bundle", "HEAD", "^" + base)
                (root / "lockfile.patch").write_text(diff + "\n")
                for file in ("repair.bundle", "lockfile.patch"):
                    (output / file).write_bytes((root / file).read_bytes())
                evidence.update(candidate=candidate, status="proposed", phase="verified")
            finally:
                command(repo, "git", "worktree", "remove", "--force", work)
    except Blocked as exc:
        evidence["reason"] = str(exc)
    except (OSError, ValueError, KeyError, TypeError, subprocess.TimeoutExpired, yaml.YAMLError):
        evidence["reason"] = "missing or invalid tool output"
    (output / "repair.json").write_text(json.dumps(evidence, indent=2) + "\n")
    return evidence


if __name__ == "__main__":
    os.environ.update(GIT_AUTHOR_NAME="Multica", GIT_COMMITTER_NAME="Multica",
                      GIT_AUTHOR_EMAIL="release@example.invalid", GIT_COMMITTER_EMAIL="release@example.invalid",
                      GIT_AUTHOR_DATE="2026-11-22T00:00:41+0800", GIT_COMMITTER_DATE="2026-11-22T00:00:41+0800")
    outcome = propose(Path(sys.argv[1]).resolve(), Path(sys.argv[2]).resolve())
    print(json.dumps(outcome))
    sys.exit(outcome["status"] != "proposed")
