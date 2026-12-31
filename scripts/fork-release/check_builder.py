"""Ensure a repair commit changed only the official Go builder patch and digest."""
from pathlib import Path
import subprocess
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent))
from go_repair import builder_match
from repair import require, version


def content(commit):
    return subprocess.check_output(["git", "show", commit + ":Dockerfile"], text=True)


def verify(before, after):
    previous, candidate = builder_match(before), builder_match(after)
    old, new = version(previous[1]), version(candidate[1])
    require(old[:2] == new[:2] and old < new and previous[2] == candidate[2]
            and "@sha256:" in candidate[0], "incompatible builder repair")
    require(before[:previous.start()] == after[:candidate.start()]
            and before[previous.end():] == after[candidate.end():], "unexpected Dockerfile changes")


if __name__ == "__main__":
    commit = sys.argv[1]
    verify(content(commit + "^"), content(commit))
