#!/usr/bin/env bash
# Push the candidate of a passed run with your own credentials. Creates the branch only; never forces.
# usage: push-local.sh <run-id>    (PUBLISH_BRANCH replaces security/<target>; GITHUB_REPOSITORY the fork)
set -euo pipefail
source "$(dirname "$(realpath "$0")")/candidate-repo.sh"
[[ $# == 1 && $1 =~ ^[0-9]+$ ]] || { echo "用法：ci/push-local.sh <run-id>" >&2; exit 2; }
repository=${GITHUB_REPOSITORY:-Comet0322/multica}
result=$(mktemp -d)
gh run download "$1" -R "$repository" -n result -D "$result"
read -r passed target sha < <(python3 -I -c '
import json, sys
d = json.load(open(sys.argv[1]))
print(str(d["passed"]).lower(), d["target"], d["sha"])' "$result/report.json")
[[ $passed == true ]] || { echo "這次執行沒有全部通過，不推送。" >&2; exit 1; }
name=${PUBLISH_BRANCH:-security/$target}
branch=refs/heads/$name

candidate_repo "$repository" "$result/candidate.bundle" "$target" "$sha"

remote=$(git ls-remote origin "$branch")
[[ -z $remote ]] || { echo "$name 已經存在，不覆寫：$remote" >&2; exit 1; }
git -c credential.helper= -c 'credential.helper=!gh auth git-credential' push origin "$sha:$branch"
echo "已建立分支 $name：$sha"
