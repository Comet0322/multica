#!/usr/bin/env python3
"""Run one verification leg. When it fails, find which upgrade broke it.

usage: verify.py js|go|web <repo> <plan.json> <out.json>

Failing units are rerun once before they count. A failure that also happens
without any upgrade is reported as such. Otherwise the upgrade commits are
bisected; the culprit gets its next strategy, and is dropped when none passes.
"""
import hashlib
import os
import re
import secrets
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.request

import common
import fix
import scanners

MAX_CULPRITS = 4
BIN = os.path.expanduser("~/.cache/fork-ci/bin")
PG_IMAGE = "pgvector/pgvector:pg17"


def run(cmd, cwd, env=None, timeout=3600):
    """Return (ok, combined output). Never raises for a failing command."""
    print("$", " ".join(cmd), flush=True)
    try:
        p = subprocess.run(cmd, cwd=cwd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                           # Test runners switch to annotation output on Actions, which hides the failing file names.
                           errors="replace", timeout=timeout,
                           env={**os.environ, "CI": "true", "GITHUB_ACTIONS": "false", **(env or {})})
    except subprocess.TimeoutExpired:
        return False, "timed out"
    output = re.sub(r"\x1b\[[0-9;]*m", "", p.stdout)
    if p.returncode:
        print(output[-6000:], flush=True)
    return p.returncode == 0, output


def excerpt(output):
    lines = output.splitlines()
    for pattern in (r" FAIL |--- FAIL|^not ok|✖|AssertionError|TypeError|error TS\d+",
                    r"ERR_|ERROR|\bError:|\berror\b"):
        keep = [i for i, line in enumerate(lines) if re.search(pattern, line)]
        if keep:
            return "\n".join(lines[i] for i in keep[:20])[:2000]
    return "\n".join(lines[-15:])[:2000]


# Test files seen failing, so a rerun runs just those, one at a time.
FAILED_FILES = {}


# ---- legs: each returns {unit: detail} for what failed -------------------------
def leg_js(repo, only=None):
    ok, out = run(["pnpm", "install", "--frozen-lockfile"], repo)
    if not ok:
        return {"install": excerpt(out)}
    failed = {}
    turbo = ["pnpm", "turbo", "run", "--continue", "--output-logs=errors-only"]
    tasks = sorted(u for u in only or [] if "#" in u and u != "@multica/docs#build")
    for task in [t for t in tasks if FAILED_FILES.get(t)]:
        package = task.split("#")[0]
        # One process per file: files sharing a worker can leak DOM into each other.
        bad = []
        for name in sorted(FAILED_FILES[task]):
            ok, out = run(["pnpm", "--filter", package, "exec", "vitest", "run", "--maxWorkers=1", name], repo)
            if not ok:
                bad.append(excerpt(out))
        if bad:
            failed[task] = "\n".join(bad)[:2000]
        tasks.remove(task)
    if only is None or tasks or "turbo" in only:
        cmd = turbo + ["typecheck", "lint", "test", "--concurrency=2"]
        if tasks:
            cmd = turbo + [*tasks, "--concurrency=1"]
        ok, out = run(cmd, repo, {"VITEST_MAX_WORKERS": "3"})
        if not ok:
            names = re.search(r"^\s*Failed:\s+(.+)$", out, re.M)
            if not names:
                failed["turbo"] = excerpt(out)
            for task in (names.group(1).split(",") if names else []):
                task = task.strip()
                package = task.split("#")[0] + ":"
                own = "\n".join(l for l in out.splitlines() if l.startswith(package)) or out
                failed[task] = excerpt(own)
                if task.endswith("#test"):
                    FAILED_FILES.setdefault(task, set()).update(
                        re.findall(r" FAIL +(?:\S+ +)??([\w./\[\]@()-]+\.test\.[jt]sx?)", own))
    for unit, cmd in [("@multica/docs#build", turbo + ["build", "--filter=@multica/docs"]),
                      ("scripts", ["pnpm", "test:scripts"])]:
        if only is None or unit in only:
            ok, out = run(cmd, repo)
            if not ok:
                failed[unit] = excerpt(out)
    for name in sorted(os.listdir(os.path.join(repo, "scripts"))):
        if name.endswith(".test.sh") and (only is None or f"scripts/{name}" in only):
            ok, out = run(["bash", f"scripts/{name}"], repo)
            if not ok:
                failed[f"scripts/{name}"] = excerpt(out)
    return failed


def leg_go(repo, only=None):
    password = secrets.token_hex(12)
    container = subprocess.check_output(
        ["docker", "run", "-d", "--rm", "-e", f"POSTGRES_PASSWORD={password}", "-e", "POSTGRES_USER=multica",
         "-e", "POSTGRES_DB=multica", "-p", "127.0.0.1::5432", PG_IMAGE, "-c", "max_connections=300"],
        text=True).strip()
    try:
        for _ in range(90):
            if subprocess.run(["docker", "exec", container, "pg_isready", "-h", "127.0.0.1", "-U", "multica"],
                              capture_output=True).returncode == 0:
                break
            time.sleep(1)
        address = subprocess.check_output(["docker", "port", container, "5432/tcp"], text=True).split()[0]
        env = {"DATABASE_URL": f"postgres://multica:{password}@{address}/multica?sslmode=disable",
               "GOTOOLCHAIN": f"go{scanners.go_directive(repo)}"}
        server = os.path.join(repo, "server")
        ok, out = run(["go", "run", "./cmd/migrate", "up"], server, env)
        if not ok:
            return {"migrate": excerpt(out)}
        packages = sorted(u for u in only or [] if u.startswith("github.com/"))
        if packages:
            ok, out = run(["bash", "../scripts/go-test-with-agent-cli-guard.sh", "--", "go", "test", "-p", "1",
                           *packages], server, env)
        else:
            ok, out = run(["bash", "scripts/test-go.sh"], repo, env)
        if ok:
            return {}
        names = sorted(set(re.findall(r"^FAIL\s+(github\.com/\S+)", out, re.M)))
        return {name: excerpt(out) for name in names} or {"go test": excerpt(out)}
    finally:
        subprocess.run(["docker", "stop", container], capture_output=True)


def tool(name, url, digest, member=None):
    path = os.path.join(BIN, name)
    if os.path.exists(path):
        return path
    os.makedirs(BIN, exist_ok=True)
    with tempfile.TemporaryDirectory() as work:
        download = os.path.join(work, "download")
        urllib.request.urlretrieve(url, download)
        with open(download, "rb") as fh:
            actual = hashlib.sha256(fh.read()).hexdigest()
        if actual != digest:
            raise RuntimeError(f"{name}: checksum mismatch")
        if member:
            subprocess.check_call(["tar", "-xzf", download, "-C", work, member])
            download = os.path.join(work, member)
        shutil.copy(download, path)
    os.chmod(path, 0o755)
    return path


def helm():
    return tool("helm", "https://get.helm.sh/helm-v3.18.4-linux-amd64.tar.gz",
                "f8180838c23d7c7d797b208861fecb591d9ce1690d8704ed1e4cb8e2add966c1", "linux-amd64/helm")


def kind():
    return tool("kind", "https://github.com/kubernetes-sigs/kind/releases/download/v0.31.0/kind-linux-amd64",
                "eb244cbafcc157dff60cf68693c14c9a75c4e6e6fedaf9cd71c58117cb93e3fa")


def leg_web(repo, only=None):
    ok, out = run(["docker", "build", "--add-host", "fonts.googleapis.com:127.0.0.1",
                   "--add-host", "fonts.gstatic.com:127.0.0.1", "-f", "Dockerfile.web",
                   "-t", "fork-ci-web:candidate", "."], repo)
    if not ok:
        return {"offline web image": excerpt(out)}
    ok, out = run(["docker", "build", "-f", "Dockerfile", "-t", "fork-ci-backend:candidate", "."], repo)
    if not ok:
        return {"backend image": excerpt(out)}
    cluster = "fork-ci-" + secrets.token_hex(4)
    work = tempfile.mkdtemp()
    env = {"KUBECONFIG": os.path.join(work, "kubeconfig")}
    try:
        steps = [
            [kind(), "create", "cluster", "--name", cluster, "--wait", "180s"],
            [kind(), "load", "docker-image", "--name", cluster, "fork-ci-web:candidate", "fork-ci-backend:candidate"],
            ["kubectl", "create", "secret", "generic", "multica-secrets",
             f"--from-literal=JWT_SECRET={secrets.token_hex(32)}",
             f"--from-literal=POSTGRES_PASSWORD={secrets.token_hex(16)}"],
            [helm(), "upgrade", "--install", "probe", "deploy/helm/multica", "--wait", "--timeout", "10m",
             "--set-string", "images.backend.repository=fork-ci-backend", "--set-string", "images.backend.tag=candidate",
             "--set-string", "images.frontend.repository=fork-ci-web", "--set-string", "images.frontend.tag=candidate"],
        ]
        for step in steps:
            ok, out = run(step, repo, env, 900)
            if not ok:
                _, pods = run(["kubectl", "get", "pods"], repo, env, 60)
                return {"kind install": excerpt(out) + "\n" + pods[-1500:]}
        ok, out = run(["kubectl", "get", "--raw",
                       "/api/v1/namespaces/default/services/http:probe-backend:http/proxy/healthz"], repo, env, 120)
        if not ok or "ok" not in out:
            return {"kind healthz": out[-500:]}
        return {}
    finally:
        run([kind(), "delete", "cluster", "--name", cluster], repo, env, 300)
        shutil.rmtree(work, ignore_errors=True)


LEGS = {"js": leg_js, "go": leg_go, "web": leg_web}


def check(leg, repo, only=None):
    """Failures that survive one rerun."""
    if leg == "js":
        helm_dir = os.path.dirname(helm())
        os.environ["PATH"] = helm_dir + os.pathsep + os.environ["PATH"]
    failed = LEGS[leg](repo, only)
    if not failed:
        return {}, []
    again = LEGS[leg](repo, set(failed))
    return again, sorted(set(failed) - set(again))


# ---- rebuilding a candidate from the plan --------------------------------------
def reset(repo, ref):
    common.git(repo, "reset", "-q", "--hard", ref)
    common.git(repo, "clean", "-qfd")


def build(repo, plan):
    """Base plus every upgrade with its chosen strategy. Returns the ops that no longer apply."""
    reset(repo, plan["base"])
    lost = []
    for op in plan["ops"]:
        if op["chosen"] == "drop":
            continue
        index, errors = fix.try_apply(repo, op, op["chosen"])
        if index is None:
            lost.append((op["id"], errors))
            op["chosen"] = "drop"
        else:
            op["chosen"] = index
    return lost


def isolate(leg, repo, plan, failed, head):
    """Demote upgrades until the failing units pass. Returns (culprits, still_failing)."""
    culprits = []
    units = set(failed)
    for _ in range(MAX_CULPRITS):
        commits = common.git(repo, "log", "--reverse", "--format=%H", f"{plan['base']}..{head}").stdout.split()
        active = [op for op in plan["ops"] if op["chosen"] != "drop"]
        if len(commits) != len(active):
            raise RuntimeError("candidate commits do not match the plan")
        low, high = 0, len(commits)
        while high - low > 1:
            middle = (low + high) // 2
            reset(repo, commits[middle - 1])
            if check(leg, repo, units)[0]:
                high = middle
            else:
                low = middle
        op = active[high - 1]
        detail = failed[sorted(units)[0]] if failed else ""
        culprit = {"op": op["id"], "units": sorted(units), "detail": detail, "tried": [op["chosen"]]}
        culprits.append(culprit)
        print(f"culprit: {op['id']} breaks {sorted(units)}", flush=True)
        choice = "drop"
        start = op["chosen"] + 1
        # Moderate and low upgrades are not worth more attempts: drop them.
        candidates = range(start, len(op["strategies"])) if op["severity"] in ("high", "critical") else ()
        for index in candidates:
            op["chosen"] = index
            build(repo, plan)
            culprit["tried"].append(index)
            if op["chosen"] != "drop" and not check(leg, repo, units)[0]:
                choice = op["chosen"]
                break
        op["chosen"] = choice
        culprit["result"] = choice
        build(repo, plan)
        head = common.git(repo, "rev-parse", "HEAD").stdout.strip()
        failed = check(leg, repo, units)[0]
        if not failed:
            return culprits, {}
        units = set(failed)
    return culprits, failed


def verify(leg, repo, plan_path, out_path):
    plan = common.read_json(plan_path)
    head = common.git(repo, "rev-parse", "HEAD").stdout.strip()
    result = {"leg": leg, "sha": head, "culprits": [], "demote": {}, "flaky": [], "failed": {}, "base_failed": {}}
    failed, result["flaky"] = check(leg, repo)
    if failed and plan["ops"]:
        before = {op["id"]: op["chosen"] for op in plan["ops"]}
        reset(repo, plan["base"])
        base_failed = check(leg, repo, set(failed))[0]
        result["base_failed"] = base_failed
        mine = {unit: detail for unit, detail in failed.items() if unit not in base_failed}
        if mine:
            result["culprits"], left = isolate(leg, repo, plan, mine, head)
            failed = {**base_failed, **left}
            result["demote"] = {op["id"]: op["chosen"] for op in plan["ops"] if op["chosen"] != before[op["id"]]}
        reset(repo, head)
    result["failed"] = failed
    result["ok"] = not failed and not result["demote"]
    common.write_json(out_path, result)
    return result


if __name__ == "__main__":
    verify(sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4])
