"""Bounded dependency-only dry run on the official v0.19.2, using the fork's repair primitives."""
from collections import defaultdict
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "fork-release"))
import repair
from repair import Blocked, command, require

TAG = "v0.19.2"
UPSTREAM = "88c2c27dfcafa429ed3a039a801a4921a18b630f"
LOCK = "pnpm-lock.yaml"
WORKSPACE = "pnpm-workspace.yaml"
MODULES = ("server/go.mod", "server/pkg/agent/testdata/real_workload/project/go.mod")
OSV = "ghcr.io/google/osv-scanner@sha256:a70ffffc2bfd33482953e5d6b64c6fcdb30239717a07b0f0d3ab2859ce3e4cde"
TRIVY = "aquasec/trivy@sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36"


def prepare(repo):
    command(repo, "git", "init", "-q")
    command(repo, "git", "fetch", "-q", "--depth=1", "--no-tags",
            "https://github.com/multica-ai/multica.git", "refs/tags/" + TAG)
    require(command(repo, "git", "rev-parse", "FETCH_HEAD^{commit}") == UPSTREAM, "official tag drift")
    command(repo, "git", "checkout", "-q", "--detach", UPSTREAM)
    require(command(repo, "pnpm", "-v") == "10.28.2", "wrong project pnpm")
    workspace = repo / WORKSPACE
    require(not {"minimumReleaseAge", "trustPolicy", "blockExoticSubdeps"}.intersection(
        yaml.safe_load(workspace.read_text())), "unexpected upstream policy")
    with workspace.open("a") as out:
        out.write("\nminimumReleaseAge: 10080\nblockExoticSubdeps: true\ntrustPolicy: no-downgrade\n")
    with (repo / ".npmrc").open("a") as out:
        out.write("min-release-age=7\n")
    command(repo, "git", "commit", "-qm", "chore: apply measurement policy only", "--", WORKSPACE, ".npmrc")
    command(repo, "git", "diff", "--quiet", UPSTREAM, "HEAD", "--", LOCK)
    return command(repo, "git", "rev-parse", "HEAD")


def ids(audit):
    return {item["github_advisory_id"] for item in audit}


def catalog_pass(repo, audit, result):
    config = yaml.safe_load((repo / WORKSPACE).read_text())
    lock = repo / LOCK
    graph = yaml.safe_load(lock.read_text())
    catalog = graph["catalogs"]["default"]
    packages = defaultdict(list)
    for row in audit:
        require(re.fullmatch(r"[@a-zA-Z0-9._/-]+", row["module_name"])
                and re.fullmatch(r"GHSA-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4}", row["github_advisory_id"])
                and all(re.fullmatch(r"[a-zA-Z0-9.+_-]+", f["version"]) for f in row["findings"]),
                "unexpected package coordinates")
        packages[row["module_name"]].append(row)
    changes = []
    for name, hits in sorted(packages.items()):
        record = result.setdefault("packages", {}).setdefault(name, {
            "advisories": sorted(ids(hits)), "installed": sorted({f["version"] for a in hits for f in a["findings"]})})
        try:
            require(name in catalog, "outside default catalog")
            require(len(changes) < 8, "bounded batch limit")
            _, old, target, selected = repair.select({name: catalog[name]}, hits)
            require(config["catalog"][name] == catalog[name]["specifier"], "catalog mismatch")
            record.update(previous=old, fixed=target)
            meta = json.loads(command(repo, "npm", "view", name + "@" + target, "--json"))
            integrity = repair.check_metadata(meta, name, target, record)
            with tempfile.TemporaryDirectory() as tmp:
                resolution = repair.verify_target(Path(tmp) / "probe", config, (repo / ".npmrc").read_text(),
                                                  name, target, integrity)
            graph = repair.project_lock(graph, name, old, target, resolution)
            changes.append((name, target, selected))
            record["status"] = "selected"
        except Blocked as exc:
            record.update(status="review", reason=str(exc))
    if not changes:
        return
    lock.write_text(yaml.safe_dump(graph, sort_keys=False, width=100000))
    command(repo, "pnpm", "install", "--lockfile-only", "--ignore-scripts", "--no-frozen-lockfile")
    require(yaml.safe_load(lock.read_text()) == graph, "unexpected graph changes")
    command(repo, "pnpm", "install", "--ignore-scripts", "--frozen-lockfile")
    remaining = command(repo, "pnpm", "audit", "--json", audit=True)
    require(ids(remaining) <= ids(audit), "new advisory during repair")
    for name, _, selected in changes:
        require(not ids(remaining).intersection(selected) and all(a["module_name"] != name for a in remaining),
                "selected advisory still present")
    require(command(repo, "git", "status", "--porcelain") == "M " + LOCK, "unexpected file changes")
    message = ", ".join(f"{name}@{target}" for name, target, _ in changes)
    command(repo, "git", "commit", "-qm", "fix(deps): " + message, "--", LOCK)
    for name, _, selected in changes:
        result["packages"][name].update(status="applied", cleared=selected, changed_resolution_policy="passed")


def full_policy(source, dest):
    command(source, "git", "checkout-index", "-a", "--prefix=" + str(dest) + "/")
    package = dest / "package.json"
    data = json.loads(package.read_text())
    del data["packageManager"]
    settings = data.pop("pnpm")
    del settings["onlyBuiltDependencies"]
    require(set(settings) == {"overrides", "patchedDependencies"}, "unexpected pnpm settings")
    with (dest / WORKSPACE).open("a") as out:
        out.write("\n" + yaml.safe_dump(settings))
    package.write_text(json.dumps(data))
    require(command(dest, "pnpm", "-v") == "12.9.1", "unexpected policy tool")
    check = subprocess.run(["pnpm", "install", "--ignore-scripts", "--lockfile-only",
                            "--frozen-lockfile", "--no-trust-lockfile"], cwd=dest, text=True,
                           capture_output=True, timeout=480)
    log = check.stdout + check.stderr
    if check.returncode:
        count = re.search(r"(\d+) lockfile entries failed verification", log)
        return {"passed": False, "codes": sorted(set(re.findall(r"ERR_PNPM_[A-Z_]+", log))),
                "rejected": int(count[1]) if count else None}
    require((dest / LOCK).read_bytes() == (source / LOCK).read_bytes(), "policy changed lockfile")
    return {"passed": True}


def dependency_scan(repo, root, tool):
    if tool == "osv":
        locks = (LOCK, *MODULES)
        run = subprocess.run(["docker", "run", "--rm", "-v", f"{repo}:/src:ro", OSV,
                              "scan", "source", "--format", "json", *["--lockfile=/src/" + f for f in locks]],
                             capture_output=True, text=True, timeout=480)
        require(run.returncode in (0, 1) and all("/src/" + f in run.stderr for f in locks),
                "OSV lockfile coverage incomplete")
        findings = {v["id"] for r in json.loads(run.stdout)["results"] for package in r["packages"]
                    for v in package["vulnerabilities"]}
        require(bool(run.returncode) == bool(findings), "OSV status disagreement")
        return findings
    if tool == "trivy":
        data = json.loads(command(repo, "docker", "run", "--rm", "-v", f"{repo}:/src:ro",
                          "-v", f"{root}/trivy:/root/.cache", TRIVY, "fs", "--scanners", "vuln",
                          "--skip-dirs", "node_modules", "--format", "json", "--output", "/dev/stdout", "/src"))
        require({LOCK, "server/go.mod"} <= {r["Target"] for r in data["Results"]}, "Trivy missing lockfile")
        return {v["VulnerabilityID"] for r in data["Results"] for v in r.get("Vulnerabilities", [])}
    text = command(repo / "server", root / "bin/govulncheck", "-json", "./...")
    decoder = json.JSONDecoder()
    records = set()
    findings = set()
    offset = 0
    while offset < len(text):
        if text[offset].isspace():
            offset += 1
            continue
        row, offset = decoder.raw_decode(text, offset)
        records.update(row.keys())
        if "finding" in row:
            findings.add(row["finding"]["osv"])
    require({"config", "SBOM", "progress"} <= records, "govulncheck incomplete")
    return findings


def compare(before, after):
    require(all(re.fullmatch(r"[A-Za-z0-9_.-]{1,90}", value) for value in before | after),
            "unexpected advisory ID")
    return dict(before=sorted(before), after=sorted(after), removed=sorted(before-after), added=sorted(after-before))


def measure(root):
    out = root / "evidence"
    out.mkdir()
    repo = root / "source"
    repo.mkdir()
    result = dict(tag=TAG, official=UPSTREAM, scope="dependency-only", scanners={}, blocked=[])
    result["preparation"] = {"minimumReleaseAge": 10080, "trustPolicy": "no-downgrade",
                             "blockExoticSubdeps": True, "min-release-age": 7}
    report = out / "measurement.json"

    def save():
        report.write_text(json.dumps(result, indent=2) + "\n")

    try:
        result["baseline"] = prepare(repo)
        initial = command(repo, "pnpm", "audit", "--json", audit=True)
        result["phase"] = "repair"
        save()
        after = root / "after"
        command(repo, "git", "worktree", "add", "-q", "--detach", after, "HEAD")
        catalog_pass(after, initial, result)
        result["candidate"] = command(after, "git", "rev-parse", "HEAD")
        if result["candidate"] != result["baseline"]:
            (out / "lockfile.patch").write_text(command(after, "git", "diff", result["baseline"], "HEAD", "--", LOCK)+"\n")
            command(after, "git", "bundle", "create", out / "candidate.bundle", "HEAD", "^" + UPSTREAM)
        result["phase"] = "verification"
        save()
        # Recreate a clean tree after the install so all scanners see only committed files.
        candidate = root / "snapshot"
        command(repo, "git", "worktree", "add", "-q", "--detach", candidate, result["candidate"])
        after_audit = command(candidate, "pnpm", "audit", "--json", audit=True)
        result["scanners"]["pnpm"] = compare(ids(initial), ids(after_audit))
        if any(ids(after_audit).intersection(entry.get("cleared", []))
               for entry in result["packages"].values()):
            result["blocked"].append("selected advisory returned")
        save()
        for label, tree in (("baseline", repo), ("candidate", candidate)):
            result[label+"_policy"] = full_policy(tree, root / (label+"-policy"))
            if not result[label+"_policy"]["passed"]:
                result["blocked"].append(label+"-policy")
            save()
        for tool in ("trivy", "osv", "govulncheck"):
            try:
                result["scanners"][tool] = compare(dependency_scan(repo, root, tool),
                                                   dependency_scan(candidate, root, tool))
            except (Blocked, ValueError, KeyError, OSError, subprocess.TimeoutExpired):
                result["blocked"].append(tool+"-coverage")
            save()
        for label, tree in (("baseline", repo), ("candidate", candidate)):
            try:
                command(tree, "pnpm", "install", "--frozen-lockfile", "--ignore-scripts")
                command(tree, "git", "diff", "--quiet", "HEAD")
                result[label+"_frozen"] = True
            except (Blocked, subprocess.TimeoutExpired):
                result[label+"_frozen"] = False
                result["blocked"].append(label+"-install")
        for tool, row in result["scanners"].items():
            print(tool, len(row["before"]), "->", len(row["after"]), "removed", row["removed"], "added", row["added"])
            if row["after"]:
                result["blocked"].append(tool)
        result["phase"] = "complete"
    except (Blocked, ValueError, KeyError, OSError, subprocess.TimeoutExpired) as exc:
        result["blocked"].append(str(exc) if isinstance(exc, Blocked) else "incomplete measurement")
    save()
    print("Measurement", result["phase"] if "phase" in result else "preparation", result["blocked"])
    return bool(result["blocked"])


if __name__ == "__main__":
    os.environ.update(GIT_AUTHOR_NAME="Multica", GIT_COMMITTER_NAME="Multica",
                      GIT_AUTHOR_EMAIL="release@example.invalid", GIT_COMMITTER_EMAIL="release@example.invalid",
                      GIT_AUTHOR_DATE="2026-12-31T00:00:00Z", GIT_COMMITTER_DATE="2026-12-31T00:00:00Z",
                      GIT_TERMINAL_PROMPT="0", GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull,
                      CI="true", GOTOOLCHAIN="go1.26.9")
    sys.exit(measure(Path.cwd()))
