"""Reconstruct a release profile using exact paths, digests and intermediate trees."""
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys


def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()


def require(condition, message):
    if not condition:
        raise SystemExit(message)


def apply(profile_file):
    profile = json.loads(profile_file.read_text())
    for step in profile["steps"]:
        patch = step["patch"]
        require(re.fullmatch(r"[a-z0-9-]+\.patch", patch), "Invalid profile patch path")
        source = profile_file.parent / patch
        require(hashlib.sha256(source.read_bytes()).hexdigest() == step["sha256"],
                f"Profile digest mismatch: {patch}")
        if step.get("remove_native_mobile"):
            require(git("rev-parse", "HEAD:apps/mobile") == step["native_tree"], "Native source tree drift")
            git("rm", "-qr", "--", "apps/mobile")
        if subprocess.run(["git", "apply", "--index", str(source)], stdout=subprocess.DEVNULL,
                          stderr=subprocess.DEVNULL).returncode:
            raise SystemExit(f"Replay conflict: {patch}")
        require(git("write-tree") == step["tree"], f"Profile tree mismatch: {patch}")
        git("commit", "-qm", step["message"])
        print(f"Replayed {patch} at {git('rev-parse', 'HEAD')}", flush=True)


if __name__ == "__main__":
    apply(Path(sys.argv[1]).resolve())
