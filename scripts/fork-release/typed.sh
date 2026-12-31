#!/usr/bin/env bash
set -euo pipefail
tool=$PWD/tools/bin/credscan
check() {
    "$tool" -dir "$1/server" ./... > "$1.check" 2>&1
    grep -Fx "credscan: 0 findings ($2 loaded packages)" "$1.check"
    [[ $(wc -l < "$1.check") == 1 ]]
}
echo "Reference server/... including tests"
check reference 280
"$tool" -dir source/server -rename ./... >rename.log 2>&1
grep -E '^credscan: renamed [0-9]+ objects in [0-9]+ files$' rename.log
[[ $(wc -l <rename.log) == 1 ]]
git -C source diff --name-only -z -- '*.go' | (cd source && xargs -0 -r gofmt -w)
(cd source/server && go build ./... && go vet ./...) >build.log 2>&1
echo "Candidate server/... including tests"
check source "$SERVER_PACKAGES"
if git -C source grep -qE 'multica:multica@|:5432/multica' -- '*.go'; then
    echo "Review new test DSN defaults"; exit 1
fi
git -C source diff --quiet HEAD
# sqlc writes the upstream names first. Only the post-rename tree may pass.
make -C source sqlc >sqlc.log 2>&1
grep -E '^credscan: renamed [0-9]+ objects in [0-9]+ files$' sqlc.log
grep -E "^credscan: [0-9]+ package errors; results may be incomplete$" sqlc.log || true
[[ -z $(git -C source status --porcelain) ]]
echo "Candidate server/... including tests"
check source "$SERVER_PACKAGES"
