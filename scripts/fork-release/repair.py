"""Propose compatible dependency updates in a disposable checkout, without changing release refs."""
from concurrent.futures import ThreadPoolExecutor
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

HERE = Path(__file__).resolve().parent


class Blocked(Exception):
    pass


def require(condition, reason):
    if not condition:
        raise Blocked(reason)


def version(text):
    require(re.fullmatch(r"(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)", text), "unsupported semver")
    return tuple(map(int, text.split(".")))


def select(catalog, advisories):
    # Each name is considered once. Do not interpret a transitive hit as a
    # direct dependency or guess which arm of a compound range is safe.
    for name in sorted(catalog):
        if not re.fullmatch(r"(?:@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*", name):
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
        width = 2
        if spec.startswith("^"):
            width = 1 if lower[0] else (2 if lower[1] else 3)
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


def project_lock(original, name, old, target, resolved, transitive=None):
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
    catalog = before.get("catalogs", {}).get("default", {})
    if name in catalog:
        catalog[name]["version"] = target
    imports = 0
    for importer in before["importers"].values():
        for section in ("dependencies", "devDependencies", "optionalDependencies"):
            if name in importer.get(section, {}):
                entry = importer[section][name]
                require(entry["version"].split("(")[0] == old,
                        "ambiguous direct constraint")
                entry["version"] = target + entry["version"][len(old):]
                imports += 1
    require(imports or transitive, "no verified dependency path")
    for owner, snapshot in before["snapshots"].items():
        for section in ("dependencies", "optionalDependencies"):
            deps = snapshot.get(section, {})
            if name not in deps:
                continue
            parent = owner.split("(")[0]
            peers = before["packages"][parent].get("peerDependencies", {})
            require(deps[name].split("(")[0] == old, "multiple transitive versions require review")
            if transitive and (parent, section) in transitive:
                pass
            else:
                minimum = re.fullmatch(r">=\s*(\d+\.\d+\.\d+)", peers.get(name, ""))
                require(minimum and version(minimum[1]) <= version(target), "review peer constraint or transitive edge")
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


def paths(graph, name):
    return [(owner, section, entries[name]) for owner, importer in sorted(graph["importers"].items())
            for section in ("dependencies", "devDependencies", "optionalDependencies")
            if name in (entries := importer.get(section, {}))]


def audit_ids(rows):
    ids = {row["github_advisory_id"] for row in rows}
    require(all(re.fullmatch(r"GHSA-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4}", entry) for entry in ids),
            "unknown advisory ID")
    return ids


def audit_paths(rows):
    return {(row["module_name"], row["github_advisory_id"]) for row in rows}


def repair_charts(repo, root, evidence, initial):
    # This expansion applies only to the reviewed v0.19.2 replay and keeps
    # both resolutions pinned. A different pair requires a new review.
    old, target = "3.8.0", "3.9.0"
    child, fixed = "5.1.1", "5.2.0"
    workspace, lock = repo / "pnpm-workspace.yaml", repo / "pnpm-lock.yaml"
    contents = workspace.read_text()
    config = yaml.safe_load(contents)
    before = yaml.safe_load(lock.read_text())
    require(config["catalog"]["recharts"] == old, "unexpected Recharts catalog constraint")
    require("reselect" not in config["catalog"] and not paths(before, "reselect"), "unexpected direct reselect")
    manifest = json.loads((repo / "package.json").read_text())
    for settings in (config, manifest.get("pnpm", {})):
        for kind in ("overrides", "patchedDependencies"):
            require(not any(re.search(r"recharts|reselect", key) for key in settings.get(kind, {})),
                    "unexpected chart resolution rules")
    require(not (repo / ".pnpmfile.cjs").exists(), "chart resolution hook requires review")

    def metadata(key):
        return json.loads(command(repo, "npm", "view", key, "--json"))

    evidence.update(phase="metadata", previous=old, fixed=target, child_previous=child, child_fixed=fixed)
    parent_before = metadata("recharts@" + old)
    parent_after = metadata("recharts@" + target)
    resolved = {}
    for name, revision, meta in (("recharts", target, parent_after),
                                 ("reselect", fixed, metadata("reselect@" + fixed))):
        package_evidence = evidence.setdefault("registry", {}).setdefault(name, {})
        integrity = check_metadata(meta, name, revision, package_evidence)
        resolved[name] = {"integrity": integrity}
    require(parent_after["dependencies"] == dict(parent_before["dependencies"], reselect=fixed)
            and parent_before["dependencies"]["reselect"] == child
            and all(parent_before.get(key) == parent_after.get(key)
                    for key in ("peerDependencies", "peerDependenciesMeta", "optionalDependencies", "engines")),
            "Recharts dependency contract changed")
    edges = {}
    for key, snapshot in before["snapshots"].items():
        for section in ("dependencies", "optionalDependencies"):
            if "reselect" not in snapshot.get(section, {}):
                continue
            owner = key.split("(")[0]
            meta = parent_before if owner == "recharts@" + old else metadata(owner)
            require(meta["name"] + "@" + meta["version"] == owner
                    and meta["dist"]["integrity"] == before["packages"][owner]["resolution"]["integrity"],
                    "reselect owner metadata mismatch")
            constraint = meta[section]["reselect"]
            if owner == "recharts@" + old:
                owner, constraint = "recharts@" + target, parent_after[section]["reselect"]
            else:
                require(re.fullmatch(r"\^5\.\d+\.\d+", constraint)
                        and version(constraint[1:]) <= version(child) < version(fixed),
                        "reselect owner does not permit both resolutions")
            edges[owner, section] = constraint
    require(("recharts@" + target, "dependencies") in edges, "missing Recharts dependency edge")
    evidence["edges"] = {f"{owner}/{section}": spec for (owner, section), spec in sorted(edges.items())}
    parent = dict(before["packages"]["recharts@" + old], resolution=resolved["recharts"])
    expected = project_lock(before, "recharts", old, target, parent)
    expected["catalogs"]["default"]["recharts"]["specifier"] = target
    expected = project_lock(expected, "reselect", child, fixed, {"resolution": resolved["reselect"]}, edges)

    evidence["phase"] = "regenerate"
    first, second = root / "charts-before", root / "charts-after"
    command(repo, "git", "checkout-index", "-a", "--prefix=" + str(first) + "/")
    require(contents.count(f"\n  recharts: {old}\n") == 1, "ambiguous Recharts catalog entry")
    workspace.write_text(contents.replace(f"\n  recharts: {old}\n", f"\n  recharts: {target}\n"))
    command(repo, "pnpm", "install", "--lockfile-only", "--ignore-scripts", "--no-frozen-lockfile")
    # pnpm can retain the old child for already-locked caret consumers. Move
    # only those verified edges, using the new resolver-generated record.
    regenerated = lock.read_text()
    require(yaml.safe_load(regenerated)["packages"]["reselect@" + fixed]["resolution"] == resolved["reselect"],
            "registry and pnpm disagree on reselect integrity")
    regenerated = re.sub(rf"(?m)^  reselect@{re.escape(child)}:(?: \{{\}}|\n    resolution: \{{integrity: [^\n]+\}})\n\n",
                         "", regenerated)
    regenerated = regenerated.replace(f"\n      reselect: {child}\n", f"\n      reselect: {fixed}\n")
    require(yaml.safe_load(regenerated) == expected, "unexpected chart graph changes")
    lock.write_text(regenerated)
    command(repo, "git", "add", "pnpm-lock.yaml", "pnpm-workspace.yaml")
    evidence["phase"] = "policy"
    command(repo, "bash", HERE / "check_lock_policy.sh", repo, root / "policy")
    evidence["changed_resolution_policy"] = "passed"
    evidence["phase"] = "frozen-install"
    command(repo, "pnpm", "install", "--ignore-scripts", "--frozen-lockfile")
    evidence["frozen"] = True
    evidence["phase"] = "chart-regression"
    command(repo, "node", HERE / "check_chart.cjs", repo, target, fixed, *sorted({owner for owner, _ in edges}))
    command(repo, "pnpm", "--filter", "@multica/ui", "test")
    evidence["chart_regression"] = "passed"
    evidence["phase"] = "re-audit"
    remaining = command(repo, "pnpm", "audit", "--json", audit=True)
    require(audit_paths(remaining) <= audit_paths(initial), "new advisory path after chart repair")
    evidence.update(before_ids=len(audit_ids(initial)), remaining_ids=len(audit_ids(remaining)),
                    cleared=sorted(audit_ids(initial) - audit_ids(remaining)))
    command(repo, "git", "checkout-index", "-a", "--prefix=" + str(second) + "/")
    from dependency_delta import comparison
    with ThreadPoolExecutor(max_workers=2) as pool:
        scans = {source: pool.submit(comparison, first, second, source, root / "charts-trivy")
                 for source in ("osv", "trivy")}
        evidence["independent_audits"] = audits = {source: scan.result()[0] for source, scan in scans.items()}
    require(all("introduced" in row for row in audits.values()), "incomplete independent chart audit")
    require(not any(row["introduced"] for row in audits.values()), "new advisory after chart repair")
    require(command(repo, "git", "status", "--porcelain") == "M  pnpm-lock.yaml\nM  pnpm-workspace.yaml",
            "unexpected chart repair files")
    evidence["phase"] = "commit"
    command(repo, "git", "commit", "-qm", f"fix(deps): pin recharts {target} with reselect {fixed}")
    return remaining


def update(repo, root, evidence, name, initial):
    config = yaml.safe_load((repo / "pnpm-workspace.yaml").read_text())
    lock = repo / "pnpm-lock.yaml"
    before = yaml.safe_load(lock.read_text())
    catalog = before.get("catalogs", {}).get("default", {})
    importers = paths(before, name)
    coordinates = []
    transitive = {}
    constraints = set()
    evidence["paths"] = [f"{owner}/{section}" for owner, section, _ in importers]
    for _, _, entry in importers:
        spec = entry["specifier"]
        if spec == "catalog:":
            require(name in catalog and config["catalog"][name] == catalog[name]["specifier"], "catalog mismatch")
            spec = catalog[name]["specifier"]
        constraints.add(spec)
        evidence["constraints"] = sorted(constraints)
        selected = select({name: {"specifier": spec, "version": entry["version"].split("(")[0]}}, initial)
        coordinates.append(selected)
    if not importers:
        require(not any(name in key for key in (config.get("overrides") or {})),
                "transitive override requires review")
        manifest = json.loads((repo / "package.json").read_text())
        require(not (repo / ".pnpmfile.cjs").exists(), "transitive resolution hook requires review")
        require(not any(name in key for key in manifest.get("pnpm", {}).get("overrides", {})),
                "transitive override requires review")
        for owner, snapshot in sorted(before["snapshots"].items()):
            parent = owner.split("(")[0]
            for section in ("dependencies", "optionalDependencies"):
                deps = snapshot.get(section, {})
                if name not in deps:
                    continue
                evidence["paths"].append(f"{owner}/{section}")
                edge = (parent, section)
                if edge in transitive:
                    continue
                pkg, _, revision = parent.rpartition("@")
                require(re.fullmatch(r"(?:@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*", pkg),
                        "unrecognized parent package")
                version(revision)
                patches = set(config.get("patchedDependencies", {})) | set(manifest.get("pnpm", {}).get("patchedDependencies", {}))
                require(not any(key in patches for key in (parent, pkg, name)), "patched package requires review")
                meta = json.loads(command(repo, "npm", "view", parent, "--json"))
                require(meta["name"] == pkg and meta["version"] == revision, "parent registry version mismatch")
                spec = meta.get(section, {}).get(name)
                require(isinstance(spec, str), "parent constraint missing")
                parent_integrity = before["packages"].get(parent, {}).get("resolution", {}).get("integrity")
                require(parent_integrity and meta["dist"]["integrity"] == parent_integrity, "parent integrity mismatch")
                transitive[edge] = spec
                constraints.add(spec)
                evidence["constraints"] = sorted(constraints)
                coordinates.append(select({name: {"specifier": spec, "version": deps[name].split("(")[0]}}, initial))
    require(coordinates, "no supported dependency path")
    require(all(row == coordinates[0] for row in coordinates), "multiple direct resolutions require review")
    _, old, target, ids = coordinates[0]
    evidence.update(package=name, previous=old, fixed=target, advisories=ids)
    evidence["phase"] = "metadata"
    metadata = json.loads(command(repo, "npm", "view", name + "@" + target, "--json"))
    integrity = check_metadata(metadata, name, target, evidence)
    evidence["phase"] = "changed-resolution-policy"
    resolved = verify_target(root / "probe", config, (repo / ".npmrc").read_text(), name, target, integrity)
    evidence["phase"] = "regenerate"
    expected = project_lock(before, name, old, target, resolved, transitive)
    lock.write_text(yaml.safe_dump(expected, sort_keys=False, width=100000))
    command(repo, "pnpm", "install", "--lockfile-only", "--ignore-scripts", "--no-frozen-lockfile")
    require(yaml.safe_load(lock.read_text()) == expected, "unexpected lockfile changes")
    evidence["phase"] = "frozen-install"
    command(repo, "pnpm", "install", "--ignore-scripts", "--frozen-lockfile")
    evidence["phase"] = "re-audit"
    remaining = command(repo, "pnpm", "audit", "--json", audit=True)
    outstanding = audit_ids(remaining)
    after_paths = audit_paths(remaining)
    require(not any(package == name for package, _ in after_paths), "target advisory still present")
    require(after_paths <= audit_paths(initial), "new advisory path after update")
    require(command(repo, "git", "status", "--porcelain") == "M pnpm-lock.yaml", "unexpected tracked changes")
    evidence.update(frozen=True, changed_resolution_policy="passed", cleared=ids,
                    before_ids=len({a["github_advisory_id"] for a in initial}),
                    remaining_ids=len(outstanding), phase="commit")
    command(repo, "git", "commit", "-qm", f"fix(deps): update {name} to {target} ({', '.join(ids)})",
            "--", "pnpm-lock.yaml")
    return remaining


def attempt(work, root, transaction, initial, operation):
    previous = command(work, "git", "rev-parse", "HEAD")
    try:
        remaining = operation(work, root, transaction, initial)
    except (Blocked, OSError, ValueError, KeyError, TypeError, subprocess.TimeoutExpired, yaml.YAMLError) as exc:
        command(work, "git", "reset", "--hard", previous)
        reason = str(exc) if isinstance(exc, Blocked) else "missing or invalid tool output"
        transaction.update(status="rejected", reason=reason)
        return initial
    transaction["status"] = "applied"
    return remaining


def propose(repo, output, allow_unchanged=False, charts=False):
    output.mkdir()
    base = command(repo, "git", "rev-parse", "HEAD")
    evidence = {"baseline": base, "phase": "checkout", "status": "blocked"}
    try:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            work = root / "proposal"
            command(repo, "git", "worktree", "add", "-q", "--detach", work, base)
            try:
                require(command(work, "pnpm", "-v") == "10.28.2", "unexpected project pnpm")
                evidence["phase"] = "audit"
                initial = command(work, "pnpm", "audit", "--json", audit=True)
                before_ids = audit_ids(initial)
                remaining = initial
                transactions = []
                evidence["transactions"] = transactions
                if charts:
                    transaction = {"package": "recharts/reselect", "phase": "selection"}
                    transactions.append(transaction)
                    with tempfile.TemporaryDirectory(dir=root) as probe:
                        remaining = attempt(work, Path(probe), transaction, remaining, repair_charts)
                for row in initial:
                    require(re.fullmatch(r"(?:@[a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9._-]*", row["module_name"])
                            and all(re.fullmatch(r"[a-zA-Z0-9.+_-]{1,90}", item["version"]) for item in row["findings"]),
                            "unexpected audit package coordinates")
                for name in sorted({row["module_name"] for row in initial}):
                    hits = [row for row in remaining if row["module_name"] == name]
                    if not hits:
                        continue
                    transaction = {"package": name, "phase": "selection", "advisories": sorted(audit_ids(hits)),
                                   "installed": sorted({finding["version"] for row in hits for finding in row["findings"]}),
                                   "fixed_ranges": sorted({row["patched_versions"] for row in hits
                                                           if re.fullmatch(r"[0-9.vx~^<>=|* -]{1,100}", row["patched_versions"])})}
                    transactions.append(transaction)
                    with tempfile.TemporaryDirectory(dir=root) as probe:
                        remaining = attempt(work, Path(probe), transaction, remaining,
                                            lambda work, root, evidence, initial: update(work, root, evidence, name, initial))
                after_ids = audit_ids(remaining)
                evidence.update(before_advisories=sorted(before_ids), after_advisories=sorted(after_ids),
                                before_ids=len(before_ids), remaining_ids=len(after_ids),
                                cleared=sorted(before_ids - after_ids))
                if len(transactions) == 1:
                    for key in ("phase", "reason", "frozen", "changed_resolution_policy"):
                        if key in transactions[0]:
                            evidence[key] = transactions[0][key]
                scanner = os.getenv("FORK_GOVULNCHECK")
                if scanner:
                    from go_repair import audit_and_update
                    try:
                        evidence["go"] = audit_and_update(work, scanner, transactions)
                    except Blocked as exc:
                        evidence["go"] = {"blocked": str(exc)}
                    except (OSError, ValueError, KeyError, TypeError, subprocess.TimeoutExpired):
                        evidence["go"] = {"blocked": "missing or invalid Go scanner output"}
                candidate = command(work, "git", "rev-parse", "HEAD")
                if candidate != base:
                    command(work, "git", "bundle", "create", root / "repair.bundle", "HEAD", "^" + base)
                    diff = command(work, "git", "diff", base, candidate, "--", "pnpm-lock.yaml", "pnpm-workspace.yaml",
                                   "server/go.mod", "server/go.sum", "Dockerfile")
                    (output / "repair.bundle").write_bytes((root / "repair.bundle").read_bytes())
                    (output / "lockfile.patch").write_text(diff + "\n")
                    evidence.update(candidate=candidate, status="proposed", phase="verified")
                else:
                    evidence.setdefault("reason", "no eligible transaction verified")
                    if allow_unchanged:
                        evidence.update(status="unchanged", phase="verified")
            finally:
                command(repo, "git", "worktree", "remove", "--force", work)
    except Blocked as exc:
        evidence["reason"] = str(exc)
    except (OSError, ValueError, KeyError, TypeError, subprocess.TimeoutExpired, yaml.YAMLError):
        evidence["reason"] = "missing or invalid tool output"
    (output / "repair.json").write_text(json.dumps(evidence, indent=2) + "\n")
    return evidence


if __name__ == "__main__":
    sys.path.insert(0, str(Path(__file__).resolve().parent))
    os.environ.update(GIT_AUTHOR_NAME="Multica", GIT_COMMITTER_NAME="Multica",
                      GIT_AUTHOR_EMAIL="release@example.invalid", GIT_COMMITTER_EMAIL="release@example.invalid",
                      GIT_AUTHOR_DATE="2026-11-22T00:00:41+0800", GIT_COMMITTER_DATE="2026-11-22T00:00:41+0800")
    outcome = propose(Path(sys.argv[1]).resolve(), Path(sys.argv[2]).resolve(),
                      "--allow-unchanged" in sys.argv[3:], "--charts-v0.19.2" in sys.argv[3:])
    print(json.dumps(outcome))
    sys.exit(outcome["status"] == "blocked")
