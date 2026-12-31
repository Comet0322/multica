# Fork acceptance

Use a trusted implementation checkout. The v0.11.0 regression and v0.19.2 upgrade have separate pinned profiles.
Validation is read-only. The bootstrap push triggers run only for changes to
this directory or the workflow on the isolated implementation branch.
Remove it when manual dispatch is available on the
maintained default branch. Run only on ephemeral Linux hosts with Docker. Never
provide production credentials, local service URLs, or an authenticated Git
checkout to the candidate. The CLI runs candidate tests on the host.

Install Node 24.21.0, npm, pnpm 12.9.1 globally (automatic project version
selection enabled), Go with toolchain downloads, Python 3 with venv and PyYAML,
Git, curl, make and Docker. Allocate a fresh directory on the large disk.
Run stages independently, even when another gate blocks.

```bash
python3 -B -m unittest discover -s scripts/fork-release
root=$(mktemp -d "${TMPDIR:-/tmp}/fork.XXXXXXXX")
failed=0
for stage in typed database frontend policy web scan; do
  bash scripts/fork-release/run.sh v0.11.0 "$stage" "$root/$stage" || failed=1
done
test "$failed" = 0
```

Every verification job fetches the official tag into a new repository and checks its full
commit. It fetches the pinned historical tip from the fork, applies each of
the 19 original diffs in order, verifies every intermediate tree, then
preserves the original commit object for v0.11.0. For v0.19.2 it applies
tree-checked profile patches and the explicit native deletion. See
[v0.19.2 reconciliation](v0.19.2/reconciliation.md). The v0.11.0 offline font diff comes
from the installed fork procedure, with mail headers and blank context padding
removed. A fixed commit identity and timestamp make the final SHA reproducible.
The bundle is incremental relative to the official base. Verify with
`git bundle verify` in a repository with that base, then check
`git bundle list-heads` against the reported candidate. A bundle alone says
nothing about acceptance. All applicable jobs must pass for the same SHA and run.

The reference is a separate detached worktree. The pinned reference's Go
credscan matches the installed scanner and includes test packages. Step 3
checks server/... before and after running make sqlc. The generated names
temporarily disagree with the renamed code during make sqlc. The final tree
must be unchanged and the final scan must load all 280 packages without errors.
The full scan additionally checks the tool module and non-Go text. The two
Python scanners and accepted list are vendored from the installed SOP. The
scan excludes Gitleaks per the fork procedure. Pack hashes pin live downloads.
Review rule drift before updating hashes. Coverage errors block, including
Semgrep partial parsing. The C rule set has no applicable files in this fixture.
Advisory and antivirus databases remain live.

## Known v0.11.0 block

This is a reproducibility fixture. The December 31, 2026 acceptance found 23
locked entries rejected by the existing trust policy, fresh dependency
advisories, Semgrep coverage errors and date-sensitive calendar failures.
These are expected to keep this historical release blocked. There is no
expected-failure override. A green replay or successful bundle upload alone
does not authorize publishing. The original storage test failure came from
the harness's restrictive umask. The private scratch parent now protects
artifacts while tests use the normal 022 mask.

## Automatic dry-run repair

Push validation enables repair. Manual dispatch can opt into it with
`repair`. The immutable baseline is always replayed first. The repair job
uses live pnpm audit data and considers affected names in lexical order.
A supported npm target has one locked resolution, compatible caret or tilde
constraints and unambiguous inclusive minimum fixes. Parent manifests supply
transitive constraints for supported registry leaf packages. Direct importers
use the existing workspace manifest and catalog. Each transaction regenerates
lock state, freezes installation and re-audits before committing. A rejected
transaction rolls back independently. Supported Go changes preserve the
existing checksum policy, the module graph outside the selected module and
the Go minor version for toolchain patches. The installed container builder
is checked separately. The builder transaction selects a compatible official
patch image, pins its digest, and rechecks live Go advisories on that toolchain.

The selected version must be mature, nondeprecated and match the registry
SHA-512 integrity. A pnpm 12 probe enforces the source age and trust policy
on that resolution. The proposal transfers the pnpm-generated record and
updates its importer and peer references. pnpm 10 regenerates the full lock
under the original catalog constraints. Only the target, integrity and peer
references can differ. Metadata changes or additional packages require review. A full frozen install
and live re-audit must clear all selected IDs without introducing new ones.
A failed transaction discards its changes. The independent full lockfile gate
still rejects pre-existing trust failures. Unrelated findings stay visible
in the full scan. Neither a repair nor a partial rerun can publish.

For a local proposal use the same scratch root as above.

```bash
here="$PWD/scripts/fork-release"
mkdir "$root/baseline"
(cd "$root/baseline" && bash "$here/replay.sh" v0.11.0)
python3 -I "$here/repair.py" "$root/baseline/source" "$root/proposal"
export REPAIR_DIR="$root/proposal"
export REPAIR_SHA=$(jq -er .candidate "$REPAIR_DIR/repair.json")
bash "$here/run.sh" v0.11.0 scan "$root/repaired-scan"
```

The output is a sanitized decision, lockfile patch and incremental commit
bundle. Every verification job independently reconstructs the parent, then
checks the repair SHA, linear ancestry and per-transaction changed paths before running its gate.
Only a separate reviewed series can promote a proposed change. The v0.19.2
workflow also checks preserved PostgreSQL data after historical migrations,
kind readiness with external PostgreSQL, and pre-upgrade objects in MinIO.

## Dependency and test triage

The historical dependency upgrades and company overrides replay with the
series. The lockfile must regenerate without changes and install frozen.
A separate verification copy uses pnpm 12 to check every existing resolution
against the seven-day and no-downgrade policies. Only the location of pnpm
settings changes there. No trust exceptions are added. A policy error or new
advisory blocks promotion. Check the listed minimum fixed version against
all advisories for that package, release date, deprecation and provenance.
Use a reviewed follow-up patch for compatible upgrades, regenerate the lock,
and rerun all gates. Never force major upgrades or skip conflicting picks.

Keep raw logs, partial diffs and scanner results local. Share only evidence/
and the verified bundle. For a conflict inspect conflicts and the unmerged
index in source. Reproduce a failing vitest file with pnpm exec vitest run
from its package. Rerun Go failures alone with -count=5 against a disposable
database. A failed job remains red until a verified rerun.

For another release add a separate reviewed series and expected tree, including
any native-only removals as explicit commits. Preserve shared browser layouts,
external Postgres and S3-compatible endpoint/path-style tests. The chart is
unchanged from the reference here. If deploy/helm changes, add kind installation,
pod readiness and health checks before enabling that tag.


## Optional publication

Publishing defaults to off. A manual dispatch must explicitly opt in on
protected main in Comet0322/multica. A push or a development branch cannot
start the publisher. Only the publisher gets contents write. It has a
fresh runner, checks out the trusted publisher and release manifest only,
and downloads immutable artifacts from the same run attempt. Re-run all
jobs together if retrying. Partial attempts cannot combine older gates.

All six jobs must succeed. The publisher checks each gate's controller SHA,
run, attempt, stage, tag, file count, candidate SHA and exit status. It
also checks the scan, the typed job's bundle digest, the bundle head and
official tag ancestry. It imports the Git objects into a temporary bare
repository and never executes candidate files.

The proposed ref names are security/vX.Y.Z for the branch and fork/vX.Y.Z
for the annotated tag. The existing v0.11.0 branch alone precludes publication.
Both destinations must be absent. One atomic push with two empty expected
values enforces create-only updates. The publisher reads back the branch,
tag object and peeled target, and refuses retries if either ref exists.
Inspect a readback mismatch manually. Never repair or overwrite a live ref
as part of a retry. Local unit tests exercise only disposable remotes.
