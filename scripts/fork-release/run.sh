#!/usr/bin/env bash
# Usage: bash scripts/fork-release/run.sh TAG STAGE NEW_DIRECTORY
set -euo pipefail
umask 077
here=$(cd "$(dirname "$0")" && pwd)
[[ $# == 3 && ( $1 == v0.11.0 || $1 == v0.19.2 ) ]] || { echo "Expected reviewed tag, stage, fresh directory"; exit 2; }
case "$2" in typed|database|frontend|policy|web|storage|scan) ;; *) exit 2;; esac
mkdir -- "$3"
cd -- "$3"
# The parent is private. Preserve the application's normal upload file modes.
umask 022
mkdir evidence tmp tools tools/bin
export TMPDIR=$PWD/tmp GOTOOLCHAIN=go1.26.11 GOMAXPROCS=4 CI=true
unset DATABASE_URL GITHUB_TOKEN GH_TOKEN NODE_AUTH_TOKEN NPM_TOKEN
phase=replay
printf 'tag=%s\nstage=%s\n' "$1" "$2" >evidence/gate.txt
trap 'rc=$?; echo "failed=$phase" >>evidence/gate.txt; echo "exit=$rc" >>evidence/gate.txt' EXIT
bash "$here/replay.sh" "$1"
trap - EXIT
go_version=$(awk '$1 == "go" { print $2 }' source/server/go.mod)
[[ $go_version =~ ^1\.[0-9]+\.[0-9]+$ ]]
export GOTOOLCHAIN=go$go_version SERVER_PACKAGES=280
if [[ $1 == v0.19.2 ]]; then export SERVER_PACKAGES=348; fi
sha=$(git -C source rev-parse HEAD)
count=$(git -C source ls-files | wc -l)
printf 'tag=%s\ncandidate=%s\nstage=%s\nfiles=%s\n' "$1" "$sha" "$2" "$count" > evidence/gate.txt
printf 'controller=%s\nrun=%s\nattempt=%s\n' "${GITHUB_SHA:-local}" "${GITHUB_RUN_ID:-local}" "${GITHUB_RUN_ATTEMPT:-local}" >>evidence/gate.txt
sha256sum candidate.bundle >>evidence/gate.txt
git -C source rev-list --max-parents=0 HEAD | sed 's/^/upstream=/' >>evidence/gate.txt
phase=setup
finish() {
    local rc=$?
    if [[ $rc != 0 ]]; then echo "failed=$phase" >>evidence/gate.txt; fi
    echo "exit=$rc" >>evidence/gate.txt
}
trap finish EXIT
case "$2" in
    typed|scan)
        (cd reference/scripts/credscan && go build -o ../../../tools/bin/credscan .)
        ;;
esac
case "$2" in
    typed)
        phase=typed
        bash "$here/typed.sh" | tee -a evidence/gate.txt
        ;;
    database)
        phase=postgres-and-tests
        if [[ $1 == v0.19.2 ]]; then export FORK_UPGRADE_DB=1; fi
        bash "$here/database.sh" > database.log 2>&1 || {
            grep -E '^FAIL[[:space:]]+github.com/multica-ai/multica/server/[[:alnum:]_/-]+' database.log |
                awk '{print $2}' >>evidence/gate.txt || true
            sed -nE 's/^--- FAIL: (Test[A-Za-z0-9_]+).*/\1/p' database.log | sort -u >>evidence/gate.txt
            echo "Migration or Go tests failed"; exit 1
        }
        echo "PostgreSQL migration and server tests passed" >>evidence/gate.txt
        ;;
    policy)
        phase=lock-verification
        if ! bash "$here/fixlock.sh" >policy.log 2>&1; then
            python3 "$here/policy.py" | tee -a evidence/gate.txt
            exit 1
        fi
        ;;
    frontend)
        curl --retry 3 -fsSL https://get.helm.sh/helm-v3.18.4-linux-amd64.tar.gz -o helm.tgz
        echo 'f8180838c23d7c7d797b208861fecb591d9ce1690d8704ed1e4cb8e2add966c1  helm.tgz' | sha256sum -c -
        tar -xzf helm.tgz linux-amd64/helm
        export PATH="$PWD/linux-amd64:$PATH"
        phase=external-chart
        helm template probe source/deploy/helm/multica --set postgres.external.enabled=true \
            --set existingSecret=external-settings --set backend.config.s3Bucket=release-probe >helm.yaml
        grep -q 'name: external-settings' helm.yaml
        grep -q 'S3_BUCKET: "release-probe"' helm.yaml
        if grep -qE 'name: DATABASE_URL|name: probe-postgres' helm.yaml; then exit 1; fi
        phase=frozen-install
        (cd source && pnpm install --frozen-lockfile) >install.log 2>&1
        echo 'frozen install passed' >> evidence/gate.txt
        phase=frontend-tests
        (cd source && bash "$here/tests.sh") | tee -a evidence/gate.txt
        ;;
    web)
        phase=offline-web
        web_image="fork-ci-web:$(git -C source rev-parse --short=12 HEAD)"
        docker build -t "$web_image" --add-host fonts.googleapis.com:127.0.0.1 --add-host fonts.gstatic.com:127.0.0.1 \
            -f source/Dockerfile.web source >offline.log 2>&1
        echo 'offline Web build passed' >>evidence/gate.txt
        if [[ $1 == v0.19.2 ]]; then
            phase=kind-and-external-postgresql
            bash "$here/upgrade.sh" "$web_image" >upgrade.log 2>&1 || {
                echo 'Kind or external PostgreSQL failed. Inspect private stage logs.'; exit 1
            }
            grep -Fx 'kind readiness, backend health and external PostgreSQL retention passed' upgrade.log >>evidence/gate.txt
        fi
        ;;
    storage)
        phase=external-minio
        bash "$here/storage.sh" >storage.log 2>&1 || {
            echo 'MinIO fixture or compatibility test failed. Inspect private stage logs.'; exit 1
        }
        tail -1 storage.log >>evidence/gate.txt
        ;;
    scan)
        phase=scanner-install
        bash "$here/tools.sh"
        phase=scanner-execution
        bash "$here/scan.sh"
        phase=scanner-results
        python3 "$here/report.py" "$sha" "$count"
        ;;
esac
phase=final-tree
[[ $(git -C source rev-parse HEAD) == "$sha" ]]
git -C source diff --quiet HEAD
