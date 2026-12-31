#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
[[ $1 == v0.11.0 ]] || { echo 'Unreviewed tag. Add a pinned release manifest.'; exit 2; }
read -r tag base reference candidate < <(python3 -I -c '
import json, sys
spec = json.load(open(sys.argv[1]))
print(*(spec[k] for k in ("tag", "base", "reference", "candidate")))
' "$here/release.json")
[[ $tag == "$1" ]]
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0
export GIT_AUTHOR_NAME=Multica GIT_AUTHOR_EMAIL=release@example.invalid
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
export GIT_AUTHOR_DATE=2026-11-22T00:00:40+0800 GIT_COMMITTER_DATE=2026-11-22T00:00:40+0800

git init -q source
cd source
git fetch -q --no-tags --depth=1 https://github.com/multica-ai/multica.git "refs/tags/$1"
[[ $(git rev-parse FETCH_HEAD^{commit}) == "$base" ]]
git fetch -q --no-tags --depth=20 https://github.com/Comet0322/multica.git "$reference"
[[ $(git rev-parse FETCH_HEAD) == "$reference" ]]
git checkout -q --detach "$base"
git worktree add -q --detach ../reference "$reference"
while read -r sha; do
    [[ $sha =~ ^[a-f0-9]{40}$ && $(git rev-parse "$sha^") == "$(git rev-parse HEAD)" ]]
    echo "Applying $sha"
    bash "$here/apply.sh" "$sha"
    [[ $(git write-tree) == "$(git rev-parse "$sha^{tree}")" ]]
    # Preserve author, message and signature only after reproducing the exact tree.
    git reset -q --soft "$sha"
done < "$here/$1.series"
[[ $(git rev-parse HEAD) == "$reference" ]]
echo "Reproduced $reference"
(cd "$here" && echo 'f91f863a452d036a559197c3503a52857f84a3703c212677ed1cef8b732d2c63  offline-fonts-v0.11.0.patch' | sha256sum -c -)
git apply --index "$here/offline-fonts-$1.patch"
git commit -qm 'fix(web): load offline fonts from workspace packages'
git rev-parse HEAD
[[ $(git rev-parse HEAD) == "$candidate" ]]
if [[ -n ${REPAIR_SHA:-} ]]; then
    bundle=$REPAIR_DIR/repair.bundle
    [[ $REPAIR_SHA =~ ^[a-f0-9]{40}$ ]]
    [[ $(git bundle list-heads "$bundle") == "$REPAIR_SHA HEAD" ]]
    git bundle verify "$bundle"
    git -c fetch.fsckObjects=true fetch -q --no-tags "$bundle" HEAD
    [[ $(git rev-parse FETCH_HEAD) == "$REPAIR_SHA" ]]
    [[ $(git show -s --format=%P FETCH_HEAD) == "$candidate" ]]
    [[ $(git diff --name-only "$candidate" FETCH_HEAD) == pnpm-lock.yaml ]]
    git checkout -q --detach "$REPAIR_SHA"
    echo "Verified lock-only proposal $REPAIR_SHA"
fi
git bundle create ../candidate.bundle HEAD "^$base"
git bundle verify ../candidate.bundle
[[ -z $(git for-each-ref) ]]
