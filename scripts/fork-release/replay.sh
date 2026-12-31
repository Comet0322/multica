#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
[[ $1 == v0.11.0 || $1 == v0.19.2 ]] || { echo 'Unreviewed tag. Add a pinned release manifest.'; exit 2; }
spec=$here/release.json
if [[ $1 == v0.19.2 ]]; then spec=$here/v0.19.2/profile.json; fi
read -r tag base reference candidate < <(python3 -I -c '
import json, sys
spec = json.load(open(sys.argv[1]))
print(*(spec[k] for k in ("tag", "base", "reference", "candidate")))
' "$spec")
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
if [[ $1 == v0.11.0 ]]; then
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
else
    python3 -I "$here/replay_profile.py" "$spec"
fi
git rev-parse HEAD
[[ $(git rev-parse HEAD) == "$candidate" ]]
if [[ -n ${REPAIR_SHA:-} ]]; then
    bundle=$REPAIR_DIR/repair.bundle
    [[ $REPAIR_SHA =~ ^[a-f0-9]{40}$ ]]
    [[ $(git bundle list-heads "$bundle") == "$REPAIR_SHA HEAD" ]]
    git bundle verify "$bundle"
    git -c fetch.fsckObjects=true fetch -q --no-tags "$bundle" HEAD
    [[ $(git rev-parse FETCH_HEAD) == "$REPAIR_SHA" ]]
    git merge-base --is-ancestor "$candidate" FETCH_HEAD
    [[ $(git rev-list --count --merges "$candidate"..FETCH_HEAD) == 0 ]]
    [[ $(git rev-list --max-parents=0 "$candidate"..FETCH_HEAD) == "" ]]
    while read -r commit; do
        files=$(git diff-tree --no-commit-id --name-only -r "$commit")
        case "$files" in
            pnpm-lock.yaml|server/go.mod|$'server/go.mod\nserver/go.sum') ;;
            $'pnpm-lock.yaml\npnpm-workspace.yaml')
                [[ $tag == v0.19.2 ]]
                diff -u <(git show "$commit^:pnpm-workspace.yaml" | sed 's/^  recharts: 3\.8\.0$/  recharts: 3.9.0/') \
                    <(git show "$commit:pnpm-workspace.yaml")
                ;;
            Dockerfile)
                python3 -I "$here/check_builder.py" "$commit"
                ;;
            *) echo 'Unexpected repair paths'; exit 1 ;;
        esac
    done < <(git rev-list "$candidate"..FETCH_HEAD)
    git checkout -q --detach "$REPAIR_SHA"
    echo "Verified dependency transactions through $REPAIR_SHA"
fi
git bundle create ../candidate.bundle HEAD "^$base"
git bundle verify ../candidate.bundle
[[ -z $(git for-each-ref) ]]
