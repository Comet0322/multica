"""Publish a verified bundle in a new bare repository. Never check out the candidate."""
import base64
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

REPO = "Comet0322/multica"
UPSTREAM = "https://github.com/multica-ai/multica.git"
DESTINATION = f"https://github.com/{REPO}.git"
MAIN = "refs/heads/main"
STAGES = ("typed", "database", "frontend", "policy", "web", "scan")
SCANNERS = {"server", "credscan", "text", "semgrep", "gitlab-c", "gosec", "govulncheck", "govulncheck-builder",
            "pnpm-audit", "osv", "trivy", "clamav", "yara"}


def require(ok, message):
    if not ok:
        raise ValueError(message)


def trusted(env, tag):
    require(env["GITHUB_REPOSITORY"] == REPO and env["GITHUB_EVENT_NAME"] == "workflow_dispatch"
            and env["GITHUB_REF"] == MAIN and env["GITHUB_REF_PROTECTED"] == "true"
            and env["GITHUB_WORKFLOW_REF"] == f"{REPO}/.github/workflows/fork-acceptance.yml@{MAIN}"
            and env["PUBLISH"] == "true" and env["RELEASE_TAG"] == tag
            and env["VERIFY_RESULT"] == "success", "Publisher disabled for this invocation")


def validate(root, spec, controller, run, attempt):
    require(re.fullmatch("[0-9a-f]{40}", controller) and run.isdecimal() and attempt.isdecimal(),
            "Invalid workflow identity")
    bundle = root / f"candidate-{attempt}" / "candidate.bundle"
    digest = hashlib.sha256(bundle.read_bytes()).hexdigest()
    for stage in STAGES:
        lines = (root / f"gate-{stage}-{attempt}" / "gate.txt").read_text().splitlines()
        expected = [f"tag={spec['tag']}", f"candidate={spec['candidate']}", f"stage={stage}",
                    f"files={spec['files']}", f"controller={controller}", f"run={run}", f"attempt={attempt}"]
        require(lines[:7] == expected and lines[-1] == "exit=0"
                and sum(line.startswith("exit=") for line in lines) == 1
                and not any(line.startswith("failed=") for line in lines),
                f"Rejected {stage} gate or workflow identity")
        # Git can encode identical objects in different packs on different hosts.
        if stage == "typed":
            require(lines[7] == f"{digest}  candidate.bundle", "Bundle checksum mismatch")
    report = json.loads((root / f"gate-scan-{attempt}" / "scan.json").read_text())
    require(report["candidate"] == spec["candidate"] and report["blocked"] == []
            and report["excluded"] == ["gitleaks"]
            and set(report["scanners"]) == SCANNERS, "Scan coverage or candidate mismatch")
    for name, row in report["scanners"].items():
        field = "findings" if name in ("server", "text", "credscan") else "blocked"
        require(row[field] == 0, f"Blocked scanner {name}")
    return bundle.resolve()


def publish(bundle, spec, upstream, destination, token=None):
    tag = spec["tag"]
    sha = spec["candidate"]
    branch = f"refs/heads/security/{tag}"
    annotation = f"refs/tags/fork/{tag}"
    env = {"PATH": os.environ["PATH"], "GIT_CONFIG_NOSYSTEM": "1",
           "GIT_CONFIG_GLOBAL": os.devnull, "GIT_TERMINAL_PROMPT": "0",
           "GIT_COMMITTER_NAME": "Fork releases", "GIT_COMMITTER_EMAIL": "release@example.invalid"}
    with tempfile.TemporaryDirectory() as work:
        def git(*args, authenticated=False):
            config = env.copy()
            if authenticated and token:
                require(destination == DESTINATION, "Unexpected publisher destination")
                auth = base64.b64encode(f"x-access-token:{token}".encode()).decode()
                config.update(GIT_CONFIG_COUNT="1", GIT_CONFIG_KEY_0="http.extraHeader",
                              GIT_CONFIG_VALUE_0="Authorization: Basic " + auth)
            return subprocess.check_output(["git", "-c", "core.hooksPath=/dev/null", *args],
                                           cwd=work, env=config, text=True).strip()

        def refs():
            rows = git("ls-remote", destination, branch, annotation, annotation + "^{}", authenticated=True)
            return {ref: oid for oid, ref in (line.split() for line in rows.splitlines())}

        git("init", "--bare", "-q")
        require(not refs(), "Branch or tag already exists. No refs changed.")
        git("fetch", "-q", "--no-tags", upstream, f"refs/tags/{tag}")
        require(git("rev-parse", "FETCH_HEAD^{commit}") == spec["base"], "Upstream drift")
        require(git("bundle", "list-heads", bundle) == f"{sha} HEAD", "Unexpected bundle head")
        git("bundle", "verify", bundle)
        git("-c", "fetch.fsckObjects=true", "fetch", "-q", "--no-tags", bundle, "HEAD")
        require(git("rev-parse", "FETCH_HEAD^{commit}") == sha, "Candidate drift")
        git("merge-base", "--is-ancestor", spec["base"], sha)
        git("tag", "-a", f"fork/{tag}", sha, "-m", f"Reviewed fork {tag} at {sha}")
        tag_oid = git("rev-parse", annotation)
        git("push", "--atomic", f"--force-with-lease={branch}:", f"--force-with-lease={annotation}:",
            destination, f"{sha}:{branch}", f"{annotation}:{annotation}", authenticated=True)
        require(refs() == {branch: sha, annotation: tag_oid, annotation + "^{}": sha},
                "Remote readback mismatch. Inspect both refs. No automatic repair.")


if __name__ == "__main__":
    spec = json.loads(Path(__file__).with_name("release.json").read_text())
    trusted(os.environ, spec["tag"])
    artifact = validate(Path(sys.argv[1]), spec, os.environ["GITHUB_SHA"],
                        os.environ["GITHUB_RUN_ID"], os.environ["GITHUB_RUN_ATTEMPT"])
    publish(artifact, spec, UPSTREAM, DESTINATION, os.environ.pop("PUBLISH_TOKEN"))
