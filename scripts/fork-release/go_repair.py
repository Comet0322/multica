"""Compatible, checksum-verified Go updates selected from live reachability findings."""
from collections import defaultdict
from datetime import datetime, timedelta, timezone
import json
import os
import re
import subprocess

from repair import Blocked, command, require, version


def records(text):
    decoder = json.JSONDecoder()
    while (text := text.lstrip()):
        value, end = decoder.raw_decode(text)
        yield value
        text = text[end:]


def scan(repo, scanner):
    stream = list(records(command(repo, scanner, "-json", "-scan=package", "./...")))
    require({"config", "SBOM", "progress"} <= {key for row in stream for key in row}, "incomplete Go audit")
    findings = defaultdict(list)
    for row in stream:
        if "finding" not in row:
            continue
        hit = row["finding"]
        require(re.fullmatch(r"GO-\d{4}-\d+", hit["osv"]), "unexpected Go advisory ID")
        frame = hit["trace"][0]
        path = frame["module"]
        require(re.fullmatch(r"[A-Za-z0-9._~/-]+", path) and not path.startswith(("-", "/", ".")),
                "unexpected Go module path")
        require(re.fullmatch(r"(?:v|go)[A-Za-z0-9.+-]{1,90}", frame["version"]), "unexpected Go version")
        findings[path].append((hit["osv"], frame["version"], hit.get("fixed_version") or ""))
    return findings


def select(module, rows):
    installed = {entry[1] for entry in rows}
    require(len(installed) == 1, "multiple installed Go versions")
    old = installed.pop()
    def as_version(value):
        return version(value.removeprefix("go").removeprefix("v"))

    require(all(re.fullmatch(r"(v|go)\d+\.\d+\.\d+", entry[2]) for entry in rows),
            "Go fix requires a reviewed release")
    fixed = max((entry[2] for entry in rows), key=as_version)
    previous, target = as_version(old), as_version(fixed)
    width = 2 if module == "stdlib" or previous[0] == 0 else 1
    require(previous < target and previous[:width] == target[:width], "incompatible Go fix")
    return old, ("go" if module == "stdlib" else "v") + ".".join(map(str, target))


def ids(findings):
    return {advisory for rows in findings.values() for advisory, _, _ in rows}


def release_age(row, metadata):
    released = datetime.fromisoformat(metadata["Time"].replace("Z", "+00:00"))
    eligible = released + timedelta(days=7)
    row["eligible_at"] = eligible.isoformat()
    require(eligible <= datetime.now(timezone.utc), "Go release too young")


def audit_and_update(work, scanner, transactions):
    repo = work / "server"
    base = json.loads(command(repo, "go", "mod", "edit", "-json"))
    require(not base.get("Replace") and not base.get("Toolchain"), "Go worktree override requires review")
    require(command(repo, "go", "env", "GOSUMDB") == "sum.golang.org"
            and command(repo, "go", "env", "GONOSUMDB") == "", "unexpected Go checksum policy")
    initial_toolchain = os.environ.get("GOTOOLCHAIN")
    os.environ["GOTOOLCHAIN"] = "go" + base["Go"]
    try:
        initial = scan(repo, scanner)
        remaining = initial
        for module, rows in sorted(initial.items()):
            selected = remaining.get(module)
            if not selected:
                continue
            row = {"package": module, "paths": ["server/go.mod"], "advisories": sorted({x[0] for x in selected}),
                   "installed": sorted({x[1] for x in rows}), "phase": "selection"}
            transactions.append(row)
            previous = command(work, "git", "rev-parse", "HEAD")
            installed_toolchain = os.environ["GOTOOLCHAIN"]
            try:
                old, fixed = select(module, selected)
                row.update(previous=old, fixed=fixed, phase="resolution")
                before = json.loads(command(repo, "go", "mod", "edit", "-json"))
                if module == "stdlib":
                    builder = re.search(r"^FROM golang:(\d+\.\d+\.\d+)-", (work / "Dockerfile").read_text(), re.M)
                    require(builder and version(builder[1]) >= version(fixed[2:]), "container toolchain needs coordinated change")
                    platform = command(repo, "go", "env", "GOHOSTOS", "GOHOSTARCH").splitlines()
                    require(len(platform) == 2 and all(re.fullmatch("[a-z0-9]+", part) for part in platform),
                            "unexpected Go host platform")
                    toolchain = "v0.0.1-" + fixed + "." + "-".join(platform)
                    info = json.loads(command(repo, "go", "list", "-m", "-json", "golang.org/toolchain@" + toolchain))
                    require(info["Path"] == "golang.org/toolchain" and info["Version"] == toolchain,
                            "Go toolchain provenance mismatch")
                    release_age(row, info)
                    os.environ["GOTOOLCHAIN"] = fixed
                    require(command(repo, "go", "env", "GOVERSION") == fixed, "Go toolchain mismatch")
                    command(repo, "go", "mod", "edit", "-go=" + fixed[2:])
                else:
                    info = json.loads(command(repo, "go", "list", "-m", "-json", module + "@" + fixed))
                    require(info["Path"] == module and info["Version"] == fixed and not info.get("Retracted"),
                            "untrusted or retracted Go fix")
                    release_age(row, info)
                    command(repo, "go", "mod", "download", module + "@" + fixed)
                    command(repo, "go", "get", module + "@" + fixed)
                after = json.loads(command(repo, "go", "mod", "edit", "-json"))
                if module == "stdlib":
                    before["Go"] = fixed[2:]
                else:
                    match = [entry for entry in before["Require"] if entry["Path"] == module]
                    require(len(match) == 1 and match[0]["Version"] == old, "Go resolution drift")
                    match[0]["Version"] = fixed
                require(before == after, "coupled Go module changes require review")
                row["phase"] = "verification"
                command(repo, "go", "mod", "verify")
                command(repo, "go", "build", "-mod=readonly", "./...")
                command(repo, "go", "vet", "-mod=readonly", "./...")
                audited = scan(repo, scanner)
                require(not set(row["advisories"]) & ids(audited), "Go advisory still present")
                require(ids(audited) <= ids(remaining), "new Go advisory after update")
                files = command(work, "git", "diff", "--name-only").splitlines()
                require(files and set(files) <= {"server/go.mod", "server/go.sum"}, "unexpected Go file changes")
                command(work, "git", "commit", "-qm", f"fix(deps): update {module} to {fixed}", "--", *files)
                remaining = audited
                row.update(status="applied", phase="verified")
            except Blocked as exc:
                command(work, "git", "reset", "--hard", previous)
                os.environ["GOTOOLCHAIN"] = installed_toolchain
                row.update(status="rejected", reason=str(exc))
            except (OSError, ValueError, KeyError, TypeError, subprocess.TimeoutExpired):
                command(work, "git", "reset", "--hard", previous)
                os.environ["GOTOOLCHAIN"] = installed_toolchain
                row.update(status="rejected", reason="missing or invalid Go tool output")
        return {"before": sorted(ids(initial)), "after": sorted(ids(remaining)),
                "removed": sorted(ids(initial) - ids(remaining))}
    finally:
        if initial_toolchain is None:
            os.environ.pop("GOTOOLCHAIN", None)
        else:
            os.environ["GOTOOLCHAIN"] = initial_toolchain
