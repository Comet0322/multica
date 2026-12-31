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


def advisory_paths(findings):
    return {(module, advisory) for module, rows in findings.items() for advisory, _, _ in rows}


def verify_scope(before, after, module, selected):
    before_paths, after_paths = advisory_paths(before), advisory_paths(after)
    require(not {(module, advisory) for advisory in selected} & after_paths,
            "Go advisory still present on the changed path")
    require(after_paths <= before_paths, "new Go advisory path after update")


BUILDER = re.compile(r"^FROM golang:(1\.\d+\.\d+)(-alpine(?:\d+\.\d+)?)(?:@sha256:[0-9a-f]{64})? AS builder$", re.M)


def builder_match(document):
    lines = list(BUILDER.finditer(document))
    require(len(lines) == 1, "unrecognized Go builder image")
    return lines[0]


def verify_toolchain_release(repo, fixed, row):
    platform = command(repo, "go", "env", "GOHOSTOS", "GOHOSTARCH").splitlines()
    require(len(platform) == 2 and all(re.fullmatch("[a-z0-9]+", part) for part in platform),
            "unexpected Go host platform")
    toolchain = "v0.0.1-" + fixed + "." + "-".join(platform)
    info = json.loads(command(repo, "go", "list", "-m", "-json", "golang.org/toolchain@" + toolchain))
    require(info["Path"] == "golang.org/toolchain" and info["Version"] == toolchain,
            "Go toolchain provenance mismatch")
    release_age(row, info)


def repair_builder(work, repo, scanner, transactions):
    dockerfile = work / "Dockerfile"
    document = dockerfile.read_text()
    builder = builder_match(document)
    os.environ["GOTOOLCHAIN"] = "go" + builder[1]
    before = scan(repo, scanner)
    selected = before.get("stdlib")
    if not selected:
        return {"before": sorted(ids(before)), "after": sorted(ids(before)), "removed": []}
    row = {"package": "stdlib", "paths": ["Dockerfile"],
           "advisories": sorted({item[0] for item in selected}), "phase": "selection"}
    transactions.append(row)
    previous = command(work, "git", "rev-parse", "HEAD")
    try:
        old, fixed = select("stdlib", selected)
        require(version(old.removeprefix("go").removeprefix("v")) == version(builder[1]), "Go builder scan drift")
        row.update(previous=old, fixed=fixed, phase="resolution")
        verify_toolchain_release(repo, fixed, row)
        image = "docker.io/library/golang:" + fixed[2:] + builder[2]
        manifest = command(work, "docker", "buildx", "imagetools", "inspect", image)
        digest = re.search(r"^Digest:\s+(sha256:[a-f0-9]{64})$", manifest, re.M)
        require(digest and re.search(r"^Name:\s+" + re.escape(image) + r"$", manifest, re.M),
                "official builder image digest missing")
        replacement = f"FROM golang:{fixed[2:]}{builder[2]}@{digest[1]} AS builder"
        dockerfile.write_text(document[:builder.start()] + replacement + document[builder.end():])
        row.update(phase="verification", image=image + "@" + digest[1])
        os.environ["GOTOOLCHAIN"] = fixed
        require(command(repo, "go", "env", "GOVERSION") == fixed, "Go builder toolchain mismatch")
        command(repo, "go", "build", "-mod=readonly", "./...")
        command(repo, "go", "vet", "-mod=readonly", "./...")
        after = scan(repo, scanner)
        verify_scope(before, after, "stdlib", row["advisories"])
        require(command(work, "git", "status", "--porcelain") == "M Dockerfile", "unexpected builder file changes")
        command(work, "git", "commit", "-qm", f"fix(deps): update the Go builder to {fixed}", "--", "Dockerfile")
        row.update(status="applied", phase="verified")
        return {"before": sorted(ids(before)), "after": sorted(ids(after)), "removed": sorted(ids(before) - ids(after))}
    except (Blocked, OSError, ValueError, KeyError, TypeError, subprocess.TimeoutExpired) as exc:
        command(work, "git", "reset", "--hard", previous)
        row.update(status="rejected", reason=str(exc) if isinstance(exc, Blocked) else "missing or invalid builder tool output")
        return {"before": sorted(ids(before)), "after": sorted(ids(before)), "removed": []}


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
                    verify_toolchain_release(repo, fixed, row)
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
                verify_scope(remaining, audited, module, row["advisories"])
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
        summary = {"before": sorted(ids(initial)), "after": sorted(ids(remaining)),
                   "removed": sorted(ids(initial) - ids(remaining)),
                   "remaining_paths": sorted(advisory_paths(remaining))}
        try:
            summary["builder"] = repair_builder(work, repo, scanner, transactions)
        except (Blocked, OSError, ValueError, KeyError, TypeError, subprocess.TimeoutExpired) as exc:
            summary["builder"] = {"blocked": str(exc) if isinstance(exc, Blocked) else "missing or invalid builder scan"}
        return summary
    finally:
        if initial_toolchain is None:
            os.environ.pop("GOTOOLCHAIN", None)
        else:
            os.environ["GOTOOLCHAIN"] = initial_toolchain
