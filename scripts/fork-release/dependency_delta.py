"""Corroborate exact before and after Git trees with independently queried sources."""
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

sys.path.insert(0, str(Path(__file__).resolve().parent))
from go_repair import builder_match, records
from repair import Blocked, audit_ids, command, require

OSV = "ghcr.io/google/osv-scanner@sha256:a70ffffc2bfd33482953e5d6b64c6fcdb30239717a07b0f0d3ab2859ce3e4cde"
TRIVY = "aquasec/trivy@sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36"
LOCKS = ("pnpm-lock.yaml", "server/go.mod", "scripts/credscan/go.mod")


def scan(tree, source, cache):
    aliases = []
    if source == "pnpm":
        findings = audit_ids(command(tree, "pnpm", "audit", "--json", audit=True))
    elif source == "osv":
        output = subprocess.run(["docker", "run", "--rm", "-v", f"{tree}:/src:ro", OSV,
                                 "scan", "source", "--format", "json",
                                 *["--lockfile=/src/" + lock for lock in LOCKS]],
                                capture_output=True, text=True, timeout=420)
        require(output.returncode in (0, 1) and all("Scanned /src/" + lock in output.stderr for lock in LOCKS),
                "OSV lockfile coverage incomplete")
        hits = [v for result in json.loads(output.stdout)["results"] for pkg in result["packages"]
                for v in pkg["vulnerabilities"]]
        findings = {v["id"] for v in hits}
        aliases = [[v["id"], *v.get("aliases", [])] for v in hits]
        require(bool(output.returncode) == bool(findings), "inconsistent OSV status")
    elif source == "trivy":
        cache.mkdir(exist_ok=True)
        report = json.loads(command(tree, "docker", "run", "--rm",
            "--user", f"{os.getuid()}:{os.getgid()}", "-v", f"{tree}:/src:ro",
            "-v", f"{cache}:/cache", TRIVY, "--cache-dir", "/cache", "fs", "--scanners", "vuln", "--format", "json",
            "--output", "/dev/stdout", "/src"))
        require(set(LOCKS) <= {result["Target"] for result in report["Results"]}, "Trivy lockfile coverage incomplete")
        findings = {v["VulnerabilityID"] for result in report["Results"] for v in result.get("Vulnerabilities", [])}
    else:
        version = re.search(r"^go (1\.\d+\.\d+)$", (tree / "server/go.mod").read_text(), re.M)
        require(version and os.environ.get("FORK_GOVULNCHECK"), "Go toolchain or scanner unavailable")
        selected = builder_match((tree / "Dockerfile").read_text())[1] if source == "go-builder" else version[1]
        data = list(records(command(tree / "server", "env", "GOTOOLCHAIN=go" + selected,
                                    os.environ["FORK_GOVULNCHECK"], "-json", "./...")))
        require({"config", "SBOM", "progress"} <= {key for row in data for key in row}, "Go audit coverage incomplete")
        findings = {row["finding"]["osv"] for row in data if "finding" in row}
        aliases = [[row["osv"]["id"], *row["osv"].get("aliases", [])] for row in data if "osv" in row]
    require(all(re.fullmatch(r"[A-Za-z0-9_.-]{1,90}", value)
                for value in findings | {value for group in aliases for value in group}), "unexpected advisory ID")
    return findings, aliases


def comparison(first, second, source, root):
    try:
        before, before_aliases = scan(first, source, root)
        after, after_aliases = (before, before_aliases) if first == second else scan(second, source, root)
        return ({"before": sorted(before), "after": sorted(after),
                 "removed": sorted(before - after), "introduced": sorted(after - before)},
                before_aliases + after_aliases)
    except Blocked as exc:
        return {"coverage_failure": str(exc)}, []
    except (ValueError, KeyError, TypeError, OSError, subprocess.TimeoutExpired):
        return {"coverage_failure": "missing or invalid scanner output"}, []


def coalesce(sets, aliases):
    groups = {}
    for group in aliases:
        equivalent = set(group)
        for advisory in group:
            equivalent.update(groups.get(advisory, ()))
        for advisory in equivalent:
            groups[advisory] = equivalent
    removed = {advisory for row in sets if "removed" in row for advisory in row["removed"]}
    present = {advisory for row in sets if "after" in row for advisory in row["after"]}
    return sorted({tuple(sorted(groups.get(advisory, {advisory}))) for advisory in removed
                   if not groups.get(advisory, {advisory}) & present})


def compare(repo, output):
    repair = json.loads((output / "repair.json").read_text())
    baseline = repair["baseline"]
    candidate = repair.get("candidate", baseline)
    require(all(re.fullmatch(r"[0-9a-f]{40}", ref) for ref in (baseline, candidate)), "invalid comparison commit")
    require(command(repo, "git", "rev-parse", "HEAD") == baseline, "baseline SHA mismatch")
    require(not command(repo, "git", "status", "--porcelain"), "baseline is dirty")
    with tempfile.TemporaryDirectory(dir=output.parent) as temp, ThreadPoolExecutor(max_workers=5) as pool:
        root = Path(temp)
        first = root / "before"
        first.mkdir()
        command(repo, "git", "checkout-index", "-a", "--prefix=" + str(first) + "/")
        second = first
        if candidate != baseline:
            second = root / "after"
            command(repo, "git", "worktree", "add", "-q", "--detach", second, candidate)
        try:
            tasks = {source: pool.submit(comparison, first, second, source, root / "trivy")
                     for source in ("pnpm", "osv", "trivy", "go", "go-builder")}
            sources, aliases = {}, []
            for source, task in tasks.items():
                sources[source], links = task.result()
                aliases.extend(links)
        finally:
            if first != second:
                command(repo, "git", "worktree", "remove", "--force", second)
    coverage = [source for source, row in sources.items() if "coverage_failure" in row]
    fixed = coalesce(sources.values(), aliases)
    evidence = dict(baseline=baseline, candidate=candidate, sources=sources, coverage_failures=coverage,
                    unique_fixed=None if coverage else len(fixed), fixed_alias_groups=fixed)
    (output / "dependency-delta.json").write_text(json.dumps(evidence, indent=2) + "\n")
    return bool(coverage or any(row.get("introduced") for row in sources.values()))


if __name__ == "__main__":
    sys.exit(compare(Path(sys.argv[1]).resolve(), Path(sys.argv[2]).resolve()))
