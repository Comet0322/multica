"""Fail closed on incomplete coverage. Never copy a scanner message or code snippet."""
import collections
import json
import os
import re
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
ACCEPTED = {s.partition("#")[0].strip() for s in (HERE / "accepted.txt").read_text().splitlines()} - {""}


def require(ok):
    if not ok:
        raise ValueError("missing or inconsistent coverage")


def identifier(s):
    require(re.fullmatch(r"[a-zA-Z0-9_@./:+-]{1,150}", s))
    return s


def review(keys):
    return sorted(identifier(k) for k in set(keys) - ACCEPTED)


def check(raw, name, count):
    rc = int((raw / (name + ".exit")).read_text())
    text = (raw / (name + ".json")).read_text()
    require(text.strip())
    if name in ("server", "credscan"):
        require(rc == 0 and not (raw / (name + ".log")).read_text().strip())
        m = re.fullmatch(r"credscan: 0 findings \(([1-9]\d*) loaded packages\)\s*", text)
        require(m and int(m[1]) == (int(os.getenv("SERVER_PACKAGES", "280")) if name == "server" else 1))
        return {"packages": int(m[1]), "findings": 0}
    if name == "text":
        rows = json.loads((raw / "text-results.json").read_text())
        require(isinstance(rows, list) and rc in (0, 1) and bool(rows) == bool(rc))
        require(re.search(rf"^credscan_text: {len(rows)} findings$", text, re.M))
        files = collections.Counter()
        for row in rows:
            require(row["rule"] == "CRED-DEFAULT" and row["line"] > 0)
            files[identifier(row["file"])] += 1
        return {"findings": len(rows), "files": files, "blocked": len(rows)}
    if name == "clamav":
        def number(field):
            return int(re.search("^" + field + r": (\d+)$", text, re.M)[1])
        require(rc == 0 and number("Known viruses") >= 1000000 and number("Scanned files") >= count)
        return {"signatures": number("Known viruses"), "blocked": number("Infected files")}
    if name in ("govulncheck", "govulncheck-builder"):
        decoder = json.JSONDecoder()
        seen = collections.Counter()
        findings = set()
        pos = 0
        while pos < len(text):
            if text[pos].isspace():
                pos += 1
                continue
            record, pos = decoder.raw_decode(text, pos)
            seen.update(record.keys())
            if "finding" in record:
                hit = record["finding"]
                findings.add((identifier(hit["osv"]), identifier(hit.get("fixed_version") or "unfixed")))
        require(rc == 0 and seen["config"] == 1 and seen["progress"] and seen["SBOM"])
        return {"advisories": sorted(findings), "blocked": len(findings)}
    data = json.loads(text)
    if name == "yara":
        require(rc == 0 and data["rules"] > 0 and data["files"] >= count)
        return {"rules": data["rules"], "skipped": data["rules_skipped"],
                "blocked": len(data["hits"]) + data["rules_skipped"]}
    if name in ("semgrep", "gitlab-c", "gosec"):
        if name == "gosec":
            require(rc in (0, 1) and not data["Golang errors"] and data["Stats"]["files"] > 0)
            hits = ["gosec:" + x["rule_id"] for x in data["Issues"]]
            require(data["Stats"]["found"] == len(hits) and bool(rc) == bool(hits))
            errors = []
        else:
            require(rc == 0 and data["version"] == "1.189.0")
            # The pinned tree contains no C or C++ source.
            require(data["paths"]["scanned"] or name == "gitlab-c")
            hits = [name + ":" + x["check_id"].split(".")[-1] for x in data["results"]]
            errors = data["errors"] + data["skipped_rules"]
        new = review(hits)
        categories = collections.Counter()
        for issue in errors:
            category = issue.get("type")
            if isinstance(category, list):
                category = category[0]
            categories[category if category in ("Internal matching error", "PartialParsing",
                       "Other syntax error", "Syntax error", "Timeout") else "Other"] += 1
        return {"hits": len(hits), "new": new, "coverage_errors": len(errors), "errors_by_type": categories,
                "blocked": len(new) + len(errors)}
    if name == "osv":
        require(rc in (0, 1) and isinstance(data["results"], list))
        log = (raw / "osv.log").read_text()
        for path in ("pnpm-lock.yaml", "server/go.mod", "scripts/credscan/go.mod"):
            require(re.search("Scanned /src/" + re.escape(path) + r" file and found [1-9]", log))
        ids = {identifier(v["id"]) for result in data["results"] for p in result["packages"]
               for v in p["vulnerabilities"]}
        require(bool(ids) == bool(rc))
        return {"advisories": sorted(ids), "blocked": len(ids)}
    if name == "trivy":
        require(rc == 0 and data["Results"])
        require({"pnpm-lock.yaml", "server/go.mod", "scripts/credscan/go.mod"}.issubset(
            r["Target"] for r in data["Results"]))
        counts = {k: sum(len(r.get(k, [])) for r in data["Results"])
                  for k in ("Vulnerabilities", "Secrets", "Misconfigurations", "Licenses")}
        ids = {identifier(hit["VulnerabilityID"]) for result in data["Results"]
               for hit in result.get("Vulnerabilities", [])}
        return {**counts, "advisories": sorted(ids), "blocked": sum(counts.values())}
    require(name == "pnpm-audit" and rc in (0, 1) and data["metadata"]["totalDependencies"] > 0)
    issues = collections.defaultdict(list)
    for advisory in data["advisories"].values():
        version = advisory["patched_versions"]
        target = re.fullmatch(r">=(\d+)\.(\d+)\.(\d+)", version)
        current = {identifier(f["version"]) for f in advisory["findings"]}
        compatible = target and all(v.split(".")[0] == target[1] != "0" for v in current)
        # One advisory may publish separate fixes for several maintained majors.
        issues[identifier(advisory["github_advisory_id"])].append({
            "package": identifier(advisory["module_name"]), "installed": sorted(current),
            "minimum": target[0] if target else "review range",
            "action": "check age, provenance and deprecation" if compatible else "manual compatibility review"})
    require(bool(issues) == bool(rc))
    return {"advisories": issues, "affected_ranges": len(data["advisories"]), "blocked": len(issues)}


def report(raw, sha, count):
    require((raw / "commit").read_text().strip() == sha)
    result = {"candidate": sha, "excluded": ["gitleaks"], "scanners": {}, "blocked": []}
    for tool in "server credscan text semgrep gitlab-c gosec govulncheck govulncheck-builder pnpm-audit osv trivy clamav yara".split():
        try:
            row = check(raw, tool, count)
        except (ValueError, KeyError, TypeError, OSError, AttributeError, IndexError):
            row = {"blocked": "missing, invalid or incomplete scanner output"}
        result["scanners"][tool] = row
        if row.get("blocked"):
            result["blocked"].append(tool)
    return result


if __name__ == "__main__":
    result = report(Path("raw"), sys.argv[1], int(sys.argv[2]))
    Path("evidence/scan.json").write_text(json.dumps(result, indent=2) + "\n")
    for key, row in result["scanners"].items():
        print(key, {k: v for k, v in row.items() if k != "advisories"})
    sys.exit(bool(result["blocked"]))
