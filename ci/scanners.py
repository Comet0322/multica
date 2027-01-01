"""Dependency advisories from pnpm audit, OSV-Scanner, Trivy and govulncheck, in one shape.

A scanner that cannot produce a result raises: a missing result is never a clean one.
"""
import json
import os
import re

import common

RANK = {"low": 1, "moderate": 2, "high": 3, "critical": 4}
TOOLS = os.environ.get("SECURITY_SCAN_HOME", os.path.expanduser("~/.cache/security-scan"))
GOVULNCHECK = os.path.expanduser("~/go/bin/govulncheck")


def severity(text, score=None):
    text = (text or "").lower()
    text = {"medium": "moderate", "unknown": ""}.get(text, text)
    if text in RANK:
        return text
    try:
        score = float(score)
    except (TypeError, ValueError):
        return "high"  # an unrated advisory is not assumed to be harmless
    return "critical" if score >= 9 else "high" if score >= 7 else "moderate" if score >= 4 else "low"


class Findings(dict):
    """(ecosystem, name, installed version) -> advisory record."""

    def add(self, eco, name, version, sev, ids, fixed, scanner):
        row = self.setdefault((eco, name, version), {
            "eco": eco, "name": name, "version": version, "severity": "low",
            "ids": set(), "fixed": set(), "scanners": set()})
        if RANK[sev] > RANK[row["severity"]]:
            row["severity"] = sev
        row["ids"] |= set(ids)
        row["fixed"] |= {f for f in fixed if f}
        row["scanners"].add(scanner)


def pnpm_audit(repo, out):
    p = common.sh(["pnpm", "audit", "--json"], cwd=repo, check=False)
    data = json.loads(p.stdout)
    if "advisories" not in data:
        raise RuntimeError(f"pnpm audit produced no result: {p.stdout[:500]}")
    for a in data["advisories"].values():
        for finding in a.get("findings", []):
            fixed = re.findall(r">=\s*(\d+\.\d+\.\d+)", a.get("patched_versions") or "")
            out.add("npm", a["module_name"], finding["version"], severity(a.get("severity")),
                    [a.get("github_advisory_id") or str(a.get("id"))], fixed, "pnpm audit")


def go_modules(repo):
    return [m for m in ("server/go.mod", "scripts/credscan/go.mod") if os.path.exists(os.path.join(repo, m))]


def osv(repo, out):
    args = [f"--lockfile=/src/{f}" for f in ["pnpm-lock.yaml"] + go_modules(repo)]
    p = common.sh(["docker", "run", "--rm", "-v", f"{os.path.abspath(repo)}:/src:ro",
                   "ghcr.io/google/osv-scanner:latest", "scan", "source", "--format", "json", *args], check=False)
    if p.returncode not in (0, 1):
        raise RuntimeError(f"osv-scanner failed ({p.returncode}): {p.stderr[-1000:]}")
    for result in json.loads(p.stdout).get("results") or []:
        for pkg in result.get("packages", []):
            info = pkg["package"]
            eco = {"npm": "npm", "Go": "go"}.get(info["ecosystem"])
            if not eco:
                continue
            scores = {i: g.get("max_severity") for g in pkg.get("groups", []) for i in g.get("ids", [])}
            for v in pkg.get("vulnerabilities", []):
                if v["id"].startswith("GO-") and info["name"] == "stdlib":
                    continue  # reachability of the standard library is govulncheck's call
                if eco == "go" and v["id"].startswith("GO-"):
                    continue
                fixed = [e["fixed"] for a in v.get("affected", []) if a.get("package", {}).get("name") == info["name"]
                         for r in a.get("ranges", []) for e in r.get("events", []) if "fixed" in e]
                sev = severity((v.get("database_specific") or {}).get("severity"), scores.get(v["id"]))
                out.add(eco, info["name"], info["version"], sev, [v["id"]], fixed, "OSV-Scanner")


def trivy(repo, out):
    cache = os.path.join(TOOLS, "trivy-cache")
    os.makedirs(cache, exist_ok=True)
    p = common.sh(["docker", "run", "--rm", "-v", f"{os.path.abspath(repo)}:/src:ro", "-v", f"{cache}:/root/.cache",
                   "aquasec/trivy:latest", "fs", "--scanners", "vuln", "--skip-dirs", "**/node_modules",
                   "--format", "json", "--quiet", "/src"])
    for result in json.loads(p.stdout).get("Results") or []:
        eco = {"pnpm": "npm", "gomod": "go"}.get(result.get("Type"))
        if not eco:
            continue
        for v in result.get("Vulnerabilities") or []:
            if v["PkgName"] == "stdlib":
                continue
            fixed = [x.strip().lstrip("v") for x in (v.get("FixedVersion") or "").split(",") if x.strip()]
            out.add(eco, v["PkgName"], v["InstalledVersion"].lstrip("v"), severity(v.get("Severity")),
                    [v["VulnerabilityID"]], fixed, "Trivy")


def json_stream(text):
    decoder, i = json.JSONDecoder(), 0
    while i < len(text):
        if text[i].isspace():
            i += 1
            continue
        obj, i = decoder.raw_decode(text, i)
        yield obj


def go_directive(repo):
    with open(os.path.join(repo, "server/go.mod")) as fh:
        return re.search(r"^go (\S+)", fh.read(), re.M).group(1)


def builder_versions(repo):
    versions = set()
    for name in ("Dockerfile", "Dockerfile.collab"):
        path = os.path.join(repo, name)
        if os.path.exists(path):
            with open(path) as fh:
                versions |= set(re.findall(r"^FROM golang:(\d+\.\d+\.\d+)-", fh.read(), re.M))
    return versions


def install_govulncheck():
    # "auto" builds it with the newest local Go, so it can also analyze the newer builder toolchain.
    common.sh(["go", "install", "golang.org/x/vuln/cmd/govulncheck@v1.9.0"], env={"GOTOOLCHAIN": "auto"})


def govulncheck(repo, out):
    """Reachable findings only; each one counts as high."""
    if not os.path.exists(GOVULNCHECK):
        install_govulncheck()
    for toolchain in sorted({go_directive(repo)} | builder_versions(repo)):
        p = common.sh([GOVULNCHECK, "-json", "./..."], cwd=os.path.join(repo, "server"), check=False,
                      env={"GOTOOLCHAIN": f"go{toolchain}"})
        messages = list(json_stream(p.stdout))
        if p.returncode or not any("config" in m for m in messages):
            raise RuntimeError(f"govulncheck failed: {p.stderr[-1000:]}")
        for m in messages:
            f = m.get("finding")
            if f and f["trace"][0].get("function"):
                frame = f["trace"][0]
                name = frame["module"]
                version = toolchain if name == "stdlib" else frame["version"].lstrip("v")
                out.add("go", name, version, "high", [f["osv"]],
                        [(f.get("fixed_version") or "").lstrip("v").removeprefix("go")], "govulncheck")


def scan(repo):
    out = Findings()
    pnpm_audit(repo, out)
    osv(repo, out)
    trivy(repo, out)
    govulncheck(repo, out)
    return out


def public(row):
    return {k: sorted(v) if isinstance(v, set) else v for k, v in row.items()}
