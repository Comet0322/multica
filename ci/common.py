"""Small helpers shared by the upgrade scripts."""
import json
import os
import re
import subprocess

REMOVED_DIRS = ["apps/mobile", "apps/desktop"]
REMOVED_WORKFLOWS = [".github/workflows/mobile-verify.yml", ".github/workflows/desktop-smoke.yml"]


def sh(cmd, cwd=None, check=True, env=None):
    """Run a command and return the completed process. cmd is a list."""
    p = subprocess.run(cmd, cwd=cwd, capture_output=True, text=True, errors="replace",
                       env={**os.environ, **(env or {})})
    if check and p.returncode:
        raise RuntimeError(f"{' '.join(cmd)} failed ({p.returncode}):\n{(p.stdout + p.stderr)[-4000:]}")
    return p


def git(repo, *args, check=True):
    return sh(["git", "-c", "core.hooksPath=/dev/null", "-c", "user.name=fork-ci",
               "-c", "user.email=fork-ci@users.noreply.github.com", *args], cwd=repo, check=check)


def commit(repo, message):
    """Commit the staged and tracked changes; return False when there is nothing to commit."""
    git(repo, "add", "-A")
    if git(repo, "diff", "--cached", "--quiet", check=False).returncode == 0:
        return False
    git(repo, "commit", "-q", "--no-verify", "-m", message)
    return True


def read_json(path, default=None):
    if not os.path.exists(path):
        return default
    with open(path) as fh:
        return json.load(fh)


def write_json(path, data):
    with open(path, "w") as fh:
        json.dump(data, fh, indent=2, ensure_ascii=False)
        fh.write("\n")


def version_key(v):
    m = re.match(r"v?(\d+)\.(\d+)\.(\d+)", v)
    return tuple(int(x) for x in m.groups()) if m else (-1, -1, -1)
