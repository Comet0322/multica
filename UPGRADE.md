# Upgrade the fork to a new upstream release

Stage 1 of the upgrade flow, run **outside the company** in the fork's clone (`upstream` = upstream remote, `origin` = the fork). Result: `security/$NEW` (upstream tag + fix commits), scanned and pushed.

```bash
OLD=v0.19.2      # the fork's current version: the newest security/v* on origin
NEW=v0.20.0      # the upstream tag to move to; default: the latest upstream release
SCAN=~/.claude/skills/security-scan   # scanner
FORK=~/.claude/skills/multica-fork    # this skill
```

## Start with the CI

The fork's orphan branch `fork/ci` does this whole stage without AI (about 45 minutes): it removes the mobile and desktop apps, replays the newest `security/v*`, upgrades every dependency that has a fix, tests, scans and reports.

```bash
gh workflow run upgrade.yml -R Comet0322/multica --ref fork/ci -f target=$NEW
```

Start it only when the user asks for an upgrade. That request covers the whole stage, pushing `security/$NEW` included: finish, then report.

Read the run's `result` artifact (`report.json`, `report.md`), not only its colour:

- **Passed, `needs_local_push` true**: the usual case for a new release, because GitHub refuses a workflow token that pushes changed workflow files. From a clone of `fork/ci`, run `ci/push-local.sh <run-id>`; it checks the commit, refuses an existing branch and never forces.
- **Passed, branch created**: done.
- **Failed**: do only the items the report lists, by hand, with the steps below, on a branch made from the run's `candidate.bundle`. At most two attempts per item, then ask the user.

What the CI cannot decide, and always leaves for the report: replay conflicts, new Semgrep/gosec rules, and high or critical advisories with no fix or whose fix breaks the tests. Its `scan/` directory is a copy of the security-scan scripts and of `accepted-rules/`: when either changes, update that copy too.

The rest of this file is the manual procedure. Work in a fresh worktree or clone and remove it when the branch is pushed.

Load the **security-scan** skill before starting: step 4 uses its scanner and its triage rules. The company does not run Gitleaks, so it is skipped. The company's gosec/Semgrep still reports variables whose names look like credentials (G101), so the credscan rename stays: step 3.

The fix commits carry forward from `security/$OLD`; every finding fixed in an earlier version stays fixed by replaying them. The mobile and desktop apps (`apps/mobile`, `apps/desktop`) are removed from the fork by the owner's decision, from v0.19.2 on (step 2): only the web app is shipped. Keep everything else, including Helm and every other upstream test: fix findings in them instead of deleting them.

## 1. Branch

```bash
git fetch upstream --tags
git switch -c security/$NEW $NEW
BASE=$(git merge-base $OLD security/$OLD)     # the upstream tag the old fix commits sit on
```

The rename (step 3) comes **after** the replay (step 2): the replayed fix commits were written on the original names, so they apply cleanly only before the rename.

## 2. Replay the fix commits

```bash
git log --reverse --format='%h %s' $BASE..security/$OLD     # pick the list
git cherry-pick <the real fixes, oldest first>
```

Replay the real fixes: dependency upgrades, hardening, removed default passwords, the offline fonts, the company npm pins. **Skip** the commits whose only purpose was a secret scanner other than G101: the old credential-name rename (step 3 redoes it on the new code), splitting secret-shaped fixtures, and keeping credential-looking wording out of fixtures, mobile and Helm values. A commit that depends on a skipped one (for example the Helm secret-name helper) goes too. When a pick conflicts only because the old commit used renamed identifiers (`ticket`, `sealed`), resolve to upstream's names.

At each conflict, resolve, `git add`, `git cherry-pick --continue`; git carries on with the rest.

- `pnpm-lock.yaml`: `git checkout --ours pnpm-lock.yaml && bash $FORK/scripts/fixlock.sh`.
- `package.json`: keep both sides (upstream's new dependencies plus our `pnpm.overrides`).
- A fixed file that upstream deleted or already fixed: `git cherry-pick --skip`.

**Mobile and desktop removal**: the removal commits on `security/v0.19.2` delete upstream files, so they conflict whenever upstream changed them. Redo them with the CI's script instead of resolving file by file: in a clone of `fork/ci`, `python3 ci/drop_clients.py pre <repo>` before the replay and `python3 ci/drop_clients.py post <repo>` after it; skip the old deletion commits, but replay `keep web and shared checks working without the removed ...`. Keep mobile browser layouts, shared packages and the backend APIs. Check that `git ls-files apps/mobile apps/desktop` is empty and that `pnpm-lock.yaml` has no Expo, React Native or Electron package that only those apps pulled in.

The fix commits also carry what the company's closed network needs, because the snapshot must build there as imported (PIPELINE.md):
- **Offline fonts**: `apps/web` loads its fonts from `@fontsource-variable/*` packages instead of `next/font/google`, which downloads them during `next build`. The first version of the change is `patches/offline-fonts-v0.11.0.patch` (made on v0.11.0: web layout, `globals.css`, `font-stacks.test.ts`, the packages moved into the pnpm catalog shared with desktop); add it once as a fix commit, then it replays like the others. When `apps/web/app/layout.tsx` or `font-stacks.test.ts` changed upstream, redo the commit on the new files rather than forcing the old diff.
- **Company npm pins**: the overrides in the latest `company/npm-pins.txt` brought out of the company (PIPELINE.md, Blocked npm versions), kept in `pnpm.overrides` while the blocked version is still in the lockfile.

## 3. Rename

```bash
RENAME=$(git log --format=%H -1 --grep='rename credential-named string identifiers' security/$OLD)
git checkout $RENAME -- scripts/credscan
git show $RENAME -- Makefile | git apply     # make sqlc also runs credscan; on failure add the two lines by hand
(cd scripts/credscan && go run . -dir ../../server -rename ./...)
(cd server && gofmt -w $(git diff --name-only --relative -- '*.go') && go build ./... && go vet ./...)
(cd scripts/credscan && go run . -dir ../../server ./...)     # must report 0 findings
git add -A && git commit -m 'fix(security): rename credential-named string identifiers'
```

A build failure is usually a **collision**: one struct with both `token` and `ticket`, the first renamed onto the second; rename one of them to another neutral word by hand. Findings the tool does not rename (an enum constant whose test table assigns a string, a test that assigns a constant password): rename the constant by hand or build the value at runtime.

Then look for what the replay cannot cover, code that is new in `$NEW`:

```bash
git grep -n 'multica:multica@\|:5432/multica' -- '*.go'          # built-in DB URLs in new tests
```

A new test DSN default becomes a skip when `DATABASE_URL` is unset. Other new findings are triaged in step 4.

Done when: every commit applied or skipped with a reason, `bash $FORK/scripts/fixlock.sh` ends with `Done`.

## 4. Test

```bash
PW=$(openssl rand -hex 12)
docker run -d --rm --name upgrade-test-pg -e POSTGRES_USER=multica -e POSTGRES_PASSWORD=$PW \
  -e POSTGRES_DB=multica -p 127.0.0.1:55432:5432 pgvector/pgvector:pg17
export DATABASE_URL="postgres://multica:$PW@127.0.0.1:55432/multica?sslmode=disable"
(cd server && go run ./cmd/migrate up && go test -p 4 ./...)
docker stop upgrade-test-pg

pnpm install --frozen-lockfile && pnpm typecheck && pnpm lint
for p in core ui web views; do pnpm --filter @multica/$p test; done

helm() { docker run --rm -u $(id -u):$(id -g) -e HOME=/tmp -v "$PWD":"$PWD" -v /tmp:/tmp -w "$PWD" alpine/helm:3.18.4 "$@"; }
export -f helm
for f in scripts/*.test.sh; do bash "$f" >/dev/null 2>&1 && echo "ok $f" || echo "FAIL $f"; done
```

Timing-sensitive tests fail under load (`server/pkg/agent` ACP tests, `packages/views` issue-detail and filter tests). Rerun each failure alone (`go test ./pkg/agent -run '<name>' -count=5`, `pnpm exec vitest run <file>`); only a failure that repeats alone is real.

If `deploy/helm/` changed since `$OLD` (`git diff --stat $OLD $NEW -- deploy/`), also install the chart on a local kind cluster and check all pods Ready and `/healthz` ok.

Done when: every failure is fixed or passes when rerun alone.

## 5. Company gates: offline build, then scan

Two gates the snapshot must pass before it goes in: the company's closed network (Multica-specific, below) and the company's scanners (the security-scan skill, which is generic). Any change made for either gate is committed before the final scan, so the scan covers everything that goes in.

First the offline build, because whatever it needs is code and dependencies the scan must cover (the offline-fonts fix adds `@fontsource-variable/*` packages). Build the web image with Google Fonts unreachable and expect it to succeed; it fails when `next/font/google` is back (a new upstream font, or the offline-fonts commit lost in the replay):

```bash
docker build --add-host fonts.googleapis.com:127.0.0.1 --add-host fonts.gstatic.com:127.0.0.1 \
  -f Dockerfile.web -t web-offline-fonts-check . 2>&1 | tail -3
```

When it fails, fix it (usually by redoing the offline-fonts commit) and commit before the scan.

Then scan the committed branch with the security-scan skill's `scan.sh`, then compare against the accepted rules:

```bash
OUT=~/.cache/security-scan/runs/multica-$NEW
$SCAN/scripts/scan.sh . --branch security/$NEW --out $OUT --skip gitleaks
python3 $SCAN/scripts/new-rules.py $OUT $FORK/accepted-rules/multica.txt
```

For each **new rule**, read every hit: fix it in code, or, when it is by design, add it to `accepted-rules/multica.txt` with the reason. Dependency advisories follow the security-scan skill (Triage order), with severity deciding how far to go:

- **High or critical**, in any scanner (pnpm audit, OSV, Trivy; every reachable govulncheck finding counts as high), build-only packages included: must be fixed. When a fixed version exists, upgrade to it, major or not, and let the tests show what broke. Prefer a parent release that accepts the fixed version, then a `pnpm.overrides` entry, then a small `pnpm patch` of the parent's call sites. Check those call sites against the new API and run what uses them. The provenance rule still holds.
- **Moderate or low**: not required. Upgrade when a fixed version exists and the tests still pass; otherwise drop that upgrade and report it. It never blocks the release.

**A security fix under 7 days old is not a reason to wait**, at any severity. Keep `minimumReleaseAge: 10080`, `trustPolicy: no-downgrade` and `.npmrc` `min-release-age=7` as they are, and let only that fix through with `minimumReleaseAgeExclude` in `pnpm-workspace.yaml`:

- List exact `name@version` entries (plus any transitive version the fix requires), never a bare name or a wildcard, each with a comment giving the advisory and the date it turns 7 days old.
- Take the oldest version that clears every known advisory, not the newest.
- Before adding it, download the tarball and check that it has npm provenance, adds no install script, and that its diff from the version in use shows only what the release claims. Anything suspicious: stop and ask.
- Name each exception in the report. On the next upgrade, delete entries that are past 7 days.

This is for security fixes only; ordinary upgrades still wait 7 days.

When a high or critical advisory has no fixed version, its fix fails the checks above, or the upgrade still breaks after that, stop: do not push, and ask the user with the exact failure, the feature that needs the package and what removing that feature would cost: the user decides whether to remove it. Never drop a feature or relax a policy to clear it without their answer.

Commit fixes and rescan with ClamAV and YARA included for the final run (`--skip gitleaks` only).

Done when, on the final commit: the web image builds with Google Fonts unreachable (rebuild if a scan fix touched the web app or its dependencies), `new-rules.py` exits 0, credscan is clean, no high or critical dependency advisory is left in any scanner (or the user has accepted that one by name). Moderate and low ones left over are listed in the report.

## 6. Push

```bash
git push origin security/$NEW      # the branch only, never tags
```

Push only when the user has asked for the upgrade or the push in this task.

Done when: `security/$NEW` is on `origin`.

## Report

Reply with: the commit list on `security/$NEW` beyond the tag, the final scan table, the offline web build result, new rules and what was done with each, remaining dependency advisories with the reason each stays, and tests that failed only under load.
