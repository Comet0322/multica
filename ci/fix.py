#!/usr/bin/env python3
"""Upgrade every dependency that has a fixed release, until a rescan finds nothing new to do.

Each upgrade is one commit and one entry in the plan, with fallback strategies the
verification step can switch to when the first one breaks a test.

usage: fix.py <repo> <plan.json>
"""
import datetime
import hashlib
import json
import os
import re
import sys
import urllib.parse
import urllib.request

import yaml

import common
import scanners
import semver

REGISTRY = "https://registry.npmjs.org"
OSV_API = "https://api.osv.dev/v1"
SECTIONS = ("dependencies", "devDependencies", "optionalDependencies")
NOW = datetime.datetime.now(datetime.timezone.utc)
MIN_AGE = datetime.timedelta(minutes=10080)
MAX_ROUNDS = 5
_cache = {}


def fetch_json(url, body=None):
    key = (url, body and json.dumps(body, sort_keys=True))
    if key not in _cache:
        request = urllib.request.Request(url, data=body and json.dumps(body).encode(),
                                         headers={"User-Agent": "fork-ci"})
        with urllib.request.urlopen(request, timeout=90) as response:
            _cache[key] = json.load(response)
    return _cache[key]


def packument(name):
    return fetch_json(f"{REGISTRY}/{urllib.parse.quote(name, safe='@')}")


def published(name, version):
    return datetime.datetime.fromisoformat(packument(name)["time"][version].replace("Z", "+00:00"))


def young(name, version):
    return NOW - published(name, version) < MIN_AGE + datetime.timedelta(minutes=30)


def install_scripts(name, version):
    scripts = packument(name)["versions"].get(version, {}).get("scripts") or {}
    return {k: v for k, v in scripts.items() if k in ("preinstall", "install", "postinstall")}


def trusted_young(name, version, old_version):
    """A release younger than the age gate needs provenance and no new install script."""
    info = packument(name)["versions"][version]
    if not info.get("dist", {}).get("attestations"):
        return "沒有來源證明（provenance）"
    old = install_scripts(name, old_version) if old_version else {}
    if install_scripts(name, version) != old and install_scripts(name, version):
        return "新增了安裝腳本"
    return None


def releases(name):
    info = packument(name)
    return sorted((v for v, meta in info["versions"].items()
                   if "-" not in v and not meta.get("deprecated") and v in info["time"]),
                  key=semver.key)


def advisories(name, versions, ecosystem="npm"):
    """version -> list of (id, severity) known to OSV."""
    result = {}
    for i in range(0, len(versions), 500):
        chunk = versions[i:i + 500]
        body = {"queries": [{"package": {"name": name, "ecosystem": ecosystem}, "version": v} for v in chunk]}
        rows = fetch_json(f"{OSV_API}/querybatch", body)["results"]
        for version, row in zip(chunk, rows):
            result[version] = [v["id"] for v in row.get("vulns") or []]
    for version, ids in result.items():
        result[version] = [(i, osv_severity(i)) for i in ids]
    return result


def osv_severity(vuln_id):
    data = fetch_json(f"{OSV_API}/vulns/{vuln_id}")
    return scanners.severity((data.get("database_specific") or {}).get("severity"), vuln_id=vuln_id)


def pick_version(name, installed, rows):
    """Oldest release that clears every advisory; same major first, then later majors."""
    floor = max((semver.key(f) for r in rows for f in r["fixed"]
                 if semver.key(f)[0] == semver.key(installed)[0] and semver.key(f) > semver.key(installed)),
                default=semver.key(installed))
    later = [v for v in releases(name) if semver.key(v) > semver.key(installed) and semver.key(v) >= floor]
    later.sort(key=lambda v: (semver.key(v)[0] != semver.key(installed)[0], semver.key(v)))
    known = advisories(name, later[:400])
    rejected = []
    # First a release with no advisory at all, then one with nothing high or critical.
    for bar in (-1, scanners.RANK["high"] - 1):
        for version in later[:400]:
            if any(scanners.RANK[s] > bar for _, s in known[version]):
                continue
            if young(name, version):
                problem = trusted_young(name, version, installed)
                if problem:
                    rejected.append(f"{name}@{version}: {problem}")
                    continue
            return version, rejected
        if max((scanners.RANK[r["severity"]] for r in rows), default=0) < scanners.RANK["high"]:
            break
    return None, rejected


# ---- the dependency graph ------------------------------------------------------
def lockfile(repo):
    with open(os.path.join(repo, "pnpm-lock.yaml")) as fh:
        return yaml.safe_load(fh)


def split_key(key):
    base = key.split("(", 1)[0]
    name, _, version = base.rpartition("@")
    return name, version


def parents_of(lock, name, versions):
    """Registry packages that depend on one of these versions."""
    out = set()
    for key, node in (lock.get("snapshots") or {}).items():
        deps = {**(node.get("dependencies") or {}), **(node.get("optionalDependencies") or {})}
        if name in deps and str(deps[name]).split("(")[0] in versions:
            out.add(split_key(key))
    return sorted(out)


def direct_users(lock, name, versions):
    """(workspace, section, specifier) for workspaces that declare one of these versions."""
    out = []
    for workspace, node in lock["importers"].items():
        for section in SECTIONS:
            row = (node.get(section) or {}).get(name)
            if row and row["version"].split("(")[0] in versions:
                out.append((workspace, section, row["specifier"]))
    return out


def dependants(lock, name, versions):
    """Workspaces that reach one of these versions through any chain."""
    reverse = {}
    for key, node in (lock.get("snapshots") or {}).items():
        deps = {**(node.get("dependencies") or {}), **(node.get("optionalDependencies") or {})}
        for dep, ref in deps.items():
            reverse.setdefault((dep, str(ref).split("(")[0]), set()).add(split_key(key))
    seen, todo = set(), [(name, v) for v in versions]
    while todo:
        item = todo.pop()
        if item not in seen:
            seen.add(item)
            todo += reverse.get(item, ())
    return sorted({w for w, node in lock["importers"].items() for section in SECTIONS
                   for dep, row in (node.get(section) or {}).items()
                   if (dep, row["version"].split("(")[0]) in seen})


def declared_range(parent, version, child):
    meta = packument(parent)["versions"].get(version, {})
    for section in ("dependencies", "optionalDependencies", "peerDependencies"):
        if child in (meta.get(section) or {}):
            return meta[section][child]
    return None


# ---- edits ---------------------------------------------------------------------
def selector(name, old_version, target):
    major = semver.key(old_version)[0]
    return f"{name}@>={major}.0.0 <{target}"


def manifest_spec(old, target):
    return target if re.match(r"^\d", old) else f"^{target}"


def add_requirement(edit, lock, name, installed, target):
    """Move every use of `installed` versions of name to target."""
    for old in installed:
        edit["overrides"][selector(name, old, target)] = target
    for workspace, section, spec in direct_users(lock, name, installed):
        edit["manifest"].append([workspace, section, name, spec, manifest_spec(spec, target)])
    if young(name, target):
        edit["age"][f"{name}@{target}"] = installed[0]


def parent_release(parent, current, child, target, mode):
    """A newer release of parent: the oldest that admits the fix, or the newest mature one."""
    later = [v for v in releases(parent) if semver.key(v) > semver.key(current) and not young(parent, v)]
    same_major = [v for v in later if semver.key(v)[0] == semver.key(current)[0]]
    if mode == "admits":
        for version in same_major:
            spec = declared_range(parent, version, child)
            if spec is None or semver.satisfies(target, spec):
                return version
        return None
    pool = same_major if mode == "newest-minor" else later
    return pool[-1] if pool else None


def strategies(lock, name, installed, target):
    """Edits to try in order: parents first, then an override with parents refreshed."""
    parents = parents_of(lock, name, set(installed))
    out = []
    for mode in ("admits", "newest-minor", "newest"):
        edit = {"overrides": {}, "manifest": [], "age": {}}
        add_requirement(edit, lock, name, installed, target)
        for parent, version in parents:
            spec = declared_range(parent, version, name)
            if mode == "admits" and (spec is None or semver.satisfies(target, spec)):
                continue
            newer = parent_release(parent, version, name, target, mode)
            if newer:
                add_requirement(edit, lock, parent, [version], newer)
        if edit not in out:
            out.append(edit)
    return out


def edit_workspace_yaml(repo, catalog, age):
    path = os.path.join(repo, "pnpm-workspace.yaml")
    with open(path) as fh:
        lines = fh.read().split("\n")
    block = None
    for i, line in enumerate(lines):
        if re.match(r"^[A-Za-z]", line):
            block = line.split(":")[0]
        elif block == "catalog":
            m = re.match(r"^  (['\"]?)([^'\":]+)\1: (.*)$", line)
            if m and m.group(2) in catalog:
                lines[i] = f"  {m.group(1)}{m.group(2)}{m.group(1)}: {catalog[m.group(2)]}"
    text = "\n".join(lines)
    current = set((yaml.safe_load(text) or {}).get("minimumReleaseAgeExclude") or [])
    new = [(k, v) for k, v in age.items() if k not in current]
    if new:
        entries = "".join(f"  # {reason}\n  - '{key}'\n" for key, reason in new)
        if re.search(r"^minimumReleaseAgeExclude:$", text, re.M):
            text = re.sub(r"^minimumReleaseAgeExclude:\n", lambda m: m.group(0) + entries, text, flags=re.M)
        else:
            text = text.rstrip("\n") + "\nminimumReleaseAgeExclude:\n" + entries
    with open(path, "w") as fh:
        fh.write(text)


def age_reason(key, why):
    name, version = split_key(key)
    ripe = (published(name, version) + MIN_AGE).strftime("%Y-%m-%dT%H:%MZ")
    return f"{why}, 7 days old on {ripe}"


def apply_npm(repo, edit, advisory_ids):
    manifest_path = os.path.join(repo, "package.json")
    root = common.read_json(manifest_path)
    overrides = root.setdefault("pnpm", {}).setdefault("overrides", {})
    # An older pin of the same release line would otherwise win over the new one.
    moved = {}
    for sel, target in edit["overrides"].items():
        name = sel.rsplit("@>=", 1)[0]
        moved.setdefault(name, []).append((int(sel.rsplit("@>=", 1)[1].split(".")[0]), target))
    for key, value in list(overrides.items()):
        child = re.split(r"(?<=[^ <=|@])>(?=[^=\s])", key)[-1]
        name = re.sub(r"(?<=.)@.*$", "", child)
        for major, target in moved.get(name, []):
            if re.match(r"^\^?~?\d", value):
                base = value.lstrip("^~")
                if semver.key(base)[0] == major and semver.key(base) < semver.key(target):
                    overrides[key] = target
    overrides.update(edit["overrides"])
    common.write_json(manifest_path, root)
    catalog = {}
    for workspace, section, name, old, new in edit["manifest"]:
        if old.startswith("catalog:"):
            with open(os.path.join(repo, "pnpm-workspace.yaml")) as fh:
                current = yaml.safe_load(fh)["catalog"][name]
            if not current.startswith("npm:"):
                catalog[name] = manifest_spec(current, new.lstrip("^~"))
            continue
        path = os.path.join(repo, workspace, "package.json")
        data = common.read_json(path)
        if name in data.get(section, {}):
            data[section][name] = new
            common.write_json(path, data)
    ids = ", ".join(advisory_ids[:3]) or "security fix"
    edit_workspace_yaml(repo, catalog, {k: age_reason(k, ids) for k in edit["age"]})


def relock(repo, edit, advisory_ids):
    """Regenerate the lockfile without ever relaxing the age or trust policy."""
    extra = {}
    for _ in range(25):
        p = common.sh(["pnpm", "install", "--lockfile-only", "--ignore-scripts", "--no-frozen-lockfile"],
                      cwd=repo, check=False)
        output = p.stdout + p.stderr
        if p.returncode == 0:
            return
        young_match = re.search(r"Version (\S+) \(released[^)]*\) of (\S+) does not", output)
        trust = re.search(r'trust downgrade for "(.+)@(\d[^"@]*)"', output)
        if young_match:
            version, name = young_match.groups()
            problem = trusted_young(name, version, previous_release(name, version))
            if problem:
                raise RuntimeError(f"{name}@{version} 未滿 7 天且{problem}")
            edit_workspace_yaml(repo, {}, {f"{name}@{version}": age_reason(
                f"{name}@{version}", "Required by " + (", ".join(advisory_ids[:3]) or "a security fix"))})
        elif trust:
            name, version = trust.groups()
            major = semver.key(version)[0]
            pool = [v for v in releases(name) if semver.key(v)[0] == major and v != version and not young(name, v)
                    and packument(name)["versions"][v].get("dist", {}).get("attestations")]
            if not pool or extra.get(name) == pool[-1]:
                raise RuntimeError(f"{name}@{version} 違反 no-downgrade（來源信任降級），沒有可替代版本")
            extra[name] = pool[-1]
            path = os.path.join(repo, "package.json")
            data = common.read_json(path)
            data["pnpm"]["overrides"][f"{name}@{version}"] = pool[-1]
            common.write_json(path, data)
        else:
            errors = [line for line in output.splitlines() if "ERR" in line]
            raise RuntimeError("pnpm 無法解析：" + " ".join(errors)[:400])
    raise RuntimeError("pnpm 重新解析超過次數上限")


def previous_release(name, version):
    older = [v for v in releases(name) if semver.key(v) < semver.key(version) and not young(name, v)]
    return older[-1] if older else None


def still_installed(repo, name, installed):
    packages = lockfile(repo).get("packages") or {}
    return [v for v in installed if f"{name}@{v}" in packages]


# ---- Go ------------------------------------------------------------------------
def apply_go(repo, edit):
    for module, version in edit.get("require", []):
        cwd = os.path.join(repo, os.path.dirname(module[0]))
        common.sh(["go", "get", f"{module[1]}@v{version}"], cwd=cwd)
        common.sh(["go", "mod", "tidy"], cwd=cwd)
    if edit.get("toolchain"):
        version = edit["toolchain"]
        for module in scanners.go_modules(repo):
            path = os.path.join(repo, module)
            with open(path) as fh:
                text = fh.read()
            current = re.search(r"^go (\S+)", text, re.M).group(1)
            if semver.key(current)[:2] == semver.key(version)[:2] and semver.key(current) < semver.key(version):
                with open(path, "w") as fh:
                    fh.write(re.sub(r"^go \S+", f"go {version}", text, count=1, flags=re.M))
        for name, image in edit.get("images", {}).items():
            path = os.path.join(repo, name)
            with open(path) as fh:
                text = fh.read()
            with open(path, "w") as fh:
                fh.write(re.sub(r"^FROM golang:\S+", f"FROM {image}", text, flags=re.M))


def builder_image(repo, name, version):
    """The same image flavour on the fixed Go patch, pinned by digest."""
    with open(os.path.join(repo, name)) as fh:
        m = re.search(r"^FROM golang:\d+\.\d+\.\d+(-[\w.]+)", fh.read(), re.M)
    if not m:
        return None
    tag = f"golang:{version}{m.group(1)}"
    p = common.sh(["docker", "buildx", "imagetools", "inspect", tag, "--format", "{{json .Manifest}}"])
    return f"{tag}@{json.loads(p.stdout)['digest']}"


def apply(repo, op, strategy):
    edit = op["strategies"][strategy]
    if op["eco"] == "go":
        apply_go(repo, edit)
        return
    apply_npm(repo, edit, op["ids"])
    relock(repo, edit, op["ids"])
    left = still_installed(repo, op["name"], op["from"])
    if left:
        raise RuntimeError(f"套用後 {op['name']}@{', '.join(left)} 仍在依賴樹中")


def message(op):
    return f"fix(deps): update {op['name']} to {op['to']} ({', '.join(op['ids'][:3])})"


def try_apply(repo, op, start=0):
    """Apply the first strategy from `start` that resolves, and commit it."""
    errors = []
    for index in range(start, len(op["strategies"])):
        try:
            apply(repo, op, index)
        except (RuntimeError, KeyError) as error:
            errors.append(str(error).split("\n")[0][:300])
            common.git(repo, "checkout", "-q", "--", ".")
            common.git(repo, "clean", "-qfd")
            continue
        if common.commit(repo, message(op)):
            return index, errors
        errors.append("套用後沒有任何變更")
    return None, errors


# ---- planning ------------------------------------------------------------------
def group(findings):
    """One group per package release line: {(eco, name, major): [records]}."""
    out = {}
    for row in findings.values():
        major = semver.key(row["version"])[0] if row["eco"] == "npm" else 0
        out.setdefault((row["eco"], row["name"], major), []).append(row)
    return out


def describe(repo, rows):
    worst = max(rows, key=lambda r: scanners.RANK[r["severity"]])["severity"]
    ids = sorted({i for r in rows for i in r["ids"]}, key=lambda i: (not i.startswith("GHSA"), i))
    name = rows[0]["name"]
    versions = sorted({r["version"] for r in rows}, key=semver.key)
    used_by = []
    if rows[0]["eco"] == "npm":
        used_by = dependants(lockfile(repo), name, versions)
    return {"eco": rows[0]["eco"], "name": name, "from": versions, "severity": worst, "ids": ids, "used_by": used_by,
            "scanners": sorted({s for r in rows for s in r["scanners"]})}


def plan_op(repo, key, rows):
    """Return (op, None) or (None, reason)."""
    eco, name, major = key
    op = describe(repo, rows)
    op["id"] = f"{eco}:{name}@{op['from'][0]}"
    if eco == "npm":
        target, rejected = pick_version(name, max(op["from"], key=semver.key), rows)
        if not target:
            return None, "沒有可用的修正版" + ("（" + "；".join(rejected[:3]) + "）" if rejected else "")
        op["to"] = target
        op["strategies"] = strategies(lockfile(repo), name, op["from"], target)
        return op, None
    fixes = []
    for row in rows:
        for advisory in row["ids"]:
            later = sorted((f for f in row["fixed"] if semver.key(f) > semver.key(row["version"])), key=semver.key)
            if later:
                fixes.append(later[0])
    if not fixes:
        return None, "沒有可用的修正版"
    op["to"] = max(fixes, key=semver.key)
    if name == "stdlib":
        images = {}
        for dockerfile in ("Dockerfile", "Dockerfile.collab"):
            if os.path.exists(os.path.join(repo, dockerfile)):
                image = builder_image(repo, dockerfile, op["to"])
                if image:
                    images[dockerfile] = image
        op["strategies"] = [{"toolchain": op["to"], "images": images}]
    else:
        modules = []
        for module in scanners.go_modules(repo):
            with open(os.path.join(repo, module)) as fh:
                if re.search(rf"^\s*(require )?{re.escape(name)} v", fh.read(), re.M):
                    modules.append([[module, name], op["to"]])
        if not modules:
            return None, "go.mod 沒有直接或間接宣告這個模組"
        op["strategies"] = [{"require": modules}]
    return op, None


def keep_policy(repo):
    """The 7-day release age and no-downgrade trust policy hold while upgrading, whatever was replayed."""
    wanted = {"minimumReleaseAge": "10080", "trustPolicy": "no-downgrade", "blockExoticSubdeps": "true"}
    path = os.path.join(repo, "pnpm-workspace.yaml")
    with open(path) as fh:
        text = fh.read()
    for key, value in wanted.items():
        line = f"{key}: {value}"
        if re.search(rf"^{key}:.*$", text, re.M):
            text = re.sub(rf"^{key}:.*$", line, text, flags=re.M)
        else:
            text = text.rstrip("\n") + f"\n{line}\n"
    with open(path, "w") as fh:
        fh.write(text)
    npmrc = os.path.join(repo, ".npmrc")
    lines = []
    if os.path.exists(npmrc):
        with open(npmrc) as fh:
            lines = [l for l in fh.read().splitlines() if not l.startswith("min-release-age=")]
    with open(npmrc, "w") as fh:
        fh.write("\n".join(lines + ["min-release-age=7"]) + "\n")
    common.commit(repo, "fix(deps): keep the release-age and trust policy")


def run(repo, plan_path):
    keep_policy(repo)
    plan = {"base": common.git(repo, "rev-parse", "HEAD").stdout.strip(), "ops": [], "skipped": []}
    attempted = set()
    findings = scanners.scan(repo)
    plan["before"] = [scanners.public(r) for r in findings.values()]
    for round_number in range(1, MAX_ROUNDS + 1):
        todo = []
        for key, rows in group(findings).items():
            signature = (key, tuple(sorted({r["version"] for r in rows})), tuple(sorted({i for r in rows for i in r["ids"]})))
            if signature not in attempted:
                attempted.add(signature)
                todo.append((key, rows))
        if not todo:
            break
        todo.sort(key=lambda item: (-max(scanners.RANK[r["severity"]] for r in item[1]), item[0]))
        progressed = False
        for key, rows in todo:
            # An earlier upgrade may already have moved this release line.
            if key[0] == "npm" and not still_installed(repo, key[1], [r["version"] for r in rows]):
                continue
            try:
                op, reason = plan_op(repo, key, rows)
            except Exception as error:  # a registry or tool failure must not hide the finding
                op, reason = None, f"查詢失敗：{error}"[:300]
            if op:
                index, errors = try_apply(repo, op)
                if index is not None:
                    op["chosen"] = index
                    plan["ops"].append(op)
                    progressed = True
                    print(f"round {round_number}: {op['name']} {op['from']} -> {op['to']} [{op['severity']}]", flush=True)
                    continue
                reason = "；".join(errors) or "沒有可套用的做法"
            entry = describe(repo, rows)
            entry["reason"] = reason
            plan["skipped"].append(entry)
            print(f"round {round_number}: skipped {key[1]}: {reason}", flush=True)
        if not progressed:
            break
        findings = scanners.scan(repo)
    plan["after"] = [scanners.public(r) for r in findings.values()]
    common.write_json(plan_path, plan)
    return plan


if __name__ == "__main__":
    run(sys.argv[1], sys.argv[2])
