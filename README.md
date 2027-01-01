# Fork upgrade CI

Upgrades the hardened Multica fork to an upstream release without AI. This
branch has no shared history with `main`.

## Trigger

Change the first line of `target` to the upstream tag and push `fork/ci`, or:

    gh workflow run upgrade.yml -R Comet0322/multica --ref fork/ci -f target=v0.20.0

Optional inputs (also accepted as `source=` and `skip=` lines in `target`):
`source` is the branch to replay (default: the latest `security/v*`), `skip`
lists commits to leave out.

## What it does

1. `prepare`: deletes the mobile and desktop apps, replays the source branch's
   fix commits on the tag, removes what only those apps needed, upgrades every
   dependency with a fixed release (`ci/fix.py`).
2. `verify`: `js`, `go` and `web` legs in parallel. A failing leg bisects the
   upgrades, tries another way to apply the culprit, and drops it if none passes.
3. `reverify`: the three legs again, only when something was demoted.
4. `scan`: the full security scan (without Gitleaks) of the final commit.
5. `report`: job summary in Traditional Chinese, plus the `result` artifact
   (`report.json`, `candidate.bundle`, `plan.json`).
6. `publish`: creates `security/<tag>` only if everything passed and the branch
   does not exist. If GitHub refuses the job token (candidates that change
   workflow files), the run still passes and `report.json` says
   `needs_local_push`; finish with `ci/push-local.sh <run-id>` from this branch.

Advisories are judged by version, for npm and Go alike, whether or not the code
is reachable: high and critical must be gone; moderate, low and unrated ones are
upgraded when a fix exists and reverted (and reported) if that breaks a test.

## Run it locally

    python3 ci/pipeline.py prepare /tmp/up --target v0.19.2
    python3 ci/verify.py js /tmp/up/repo /tmp/up/candidate/plan.json /tmp/up/verify-js.json   # also go, web
    python3 ci/gate.py /tmp/up/repo /tmp/up/scan /tmp/up/gate.json
    python3 ci/report.py /tmp/up/candidate /tmp/up /tmp/up/result

`scan/` is a copy of the security-scan skill's scripts and the fork's accepted
rules; refresh it from the skill rather than editing it here.
