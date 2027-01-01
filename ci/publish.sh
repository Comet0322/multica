#!/usr/bin/env bash
# Create security/<target> from a verified bundle. Never overwrites, never runs the candidate.
# When GitHub refuses the job token permission to push, the run still ends normally and
# report.json says needs_local_push, to be finished with push-local.sh.
# usage: publish.sh <result-dir> <target> <sha>    (PUBLISH_BRANCH replaces security/<target>)
set -euo pipefail
source "$(dirname "$(realpath "$0")")/candidate-repo.sh"
result=$(realpath "$1") target=$2 sha=$3
name=${PUBLISH_BRANCH:-security/$target}
branch=refs/heads/$name
say() { echo "$*"; echo "$*" >>"${GITHUB_STEP_SUMMARY:-/dev/null}"; }

candidate_repo "$GITHUB_REPOSITORY" "$result/candidate.bundle" "$target" "$sha"

if [[ -n $(git ls-remote origin "$branch") ]]; then
    say "$name 已經存在，不覆寫。候選版本 $sha 存在產物 result 的 candidate.bundle。"
    exit 0
fi
auth=$(printf 'x-access-token:%s' "$GH_TOKEN" | base64 -w0)
if output=$(git -c "http.extraHeader=Authorization: Basic $auth" push --force-with-lease="$branch:" origin "$sha:$branch" 2>&1); then
    echo "$output"
    say "已建立分支 $name：$sha"
    exit 0
fi
echo "$output"
# Only a refused permission has a way around it; any other failure fails the job.
grep -qE 'refusing to allow .* to create or update workflow|Permission to .* denied|requested URL returned error: 403' <<<"$output"

run_url="${GITHUB_SERVER_URL:-https://github.com}/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID"
python3 -I - "$result" "$sha" "$run_url" "$GITHUB_RUN_ID" "$output" <<'PY'
import json, re, sys
result, sha, run_url, run_id, output = sys.argv[1:]
with open(f"{result}/report.json") as fh:
    data = json.load(fh)
reason = next((l.strip() for l in output.splitlines() if re.search("refusing|denied|403", l)), "")
data.update(needs_local_push=True, push_sha=sha, bundle=f"{run_url} 的產物 result/candidate.bundle",
            push_command=f"ci/push-local.sh {run_id}", push_refused=reason)
with open(f"{result}/report.json", "w") as fh:
    json.dump(data, fh, indent=2, ensure_ascii=False)
text = "\n".join(["", "## 還差一步：需要在你的電腦推送", "",
                  "GitHub 不讓自動流程推送這個版本（通常是因為提交包含 workflow 檔）。檢查本身已經全部通過。", "",
                  "- needs_local_push=true", f"- 提交：`{sha}`", f"- bundle：{data['bundle']}",
                  f"- GitHub 的訊息：{reason}",
                  f"- 在 `fork/ci` 分支的目錄執行：`{data['push_command']}`", ""])
with open(f"{result}/report.md", "a") as fh:
    fh.write(text)
PY
sed -n '/^## 還差一步/,$p' "$result/report.md" >>"${GITHUB_STEP_SUMMARY:-/dev/null}"
echo "::warning::needs_local_push=true sha=$sha"
