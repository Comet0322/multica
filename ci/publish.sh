#!/usr/bin/env bash
# Create security/<target> from a verified bundle. Never overwrites, never runs the candidate.
# usage: publish.sh <bundle> <target> <sha>
set -euo pipefail
bundle=$(realpath "$1") target=$2 sha=$3
[[ $target =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && $sha =~ ^[0-9a-f]{40}$ ]]
branch=refs/heads/security/$target
say() { echo "$*"; echo "$*" >>"${GITHUB_STEP_SUMMARY:-/dev/null}"; }

work=$(mktemp -d)
git clone -q --bare --filter=blob:none "https://github.com/${GITHUB_REPOSITORY}.git" "$work"
cd "$work"
git fetch -q --no-tags https://github.com/multica-ai/multica.git "refs/tags/$target:refs/tags/$target"
git fetch -q "$bundle" candidate
[[ $(git rev-parse FETCH_HEAD) == "$sha" ]]
git merge-base --is-ancestor "$target" "$sha"

if [[ -n $(git ls-remote origin "$branch") ]]; then
    say "security/$target 已經存在，不覆寫。候選版本 $sha 存在產物 result 的 candidate.bundle。"
    exit 0
fi
auth=$(printf 'x-access-token:%s' "$GH_TOKEN" | base64 -w0)
if git -c "http.extraHeader=Authorization: Basic $auth" push --force-with-lease="$branch:" origin "$sha:$branch"; then
    say "已建立分支 security/$target：$sha"
else
    say "GitHub 拒絕推送（通常是因為提交包含 workflow 檔）。請在本機執行："
    say '```'
    say "git fetch https://github.com/multica-ai/multica.git refs/tags/$target:refs/tags/$target"
    say "git fetch candidate.bundle candidate && git push origin $sha:$branch"
    say '```'
fi
