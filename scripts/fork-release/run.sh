#!/usr/bin/env bash
# Usage: bash scripts/fork-release/run.sh TAG STAGE NEW_DIRECTORY
set -euo pipefail
umask 077
here=$(cd "$(dirname "$0")" && pwd)
[[ $# == 3 && $1 == v0.11.0 ]] || { echo "Expected reviewed tag v0.11.0, stage, fresh directory"; exit 2; }
case "$2" in typed|database|frontend|policy|web|scan) ;; *) exit 2;; esac
mkdir -- "$3"
cd -- "$3"
mkdir evidence tmp tools tools/bin
export TMPDIR=$PWD/tmp GOTOOLCHAIN=go1.26.11 GOMAXPROCS=4 CI=true
unset DATABASE_URL GITHUB_TOKEN GH_TOKEN NODE_AUTH_TOKEN NPM_TOKEN
bash "$here/replay.sh" "$1"
sha=$(git -C source rev-parse HEAD)
count=$(git -C source ls-files | wc -l)
printf 'tag=%s\ncandidate=%s\nstage=%s\nfiles=%s\n' "$1" "$sha" "$2" "$count" > evidence/gate.txt
sha256sum candidate.bundle >>evidence/gate.txt
trap 'echo "exit=$?" >> evidence/gate.txt' EXIT
case "$2" in
    typed|scan)
        (cd reference/scripts/credscan && go build -o ../../../tools/bin/credscan .)
        ;;
esac
case "$2" in
    typed)
        bash "$here/typed.sh" | tee -a evidence/gate.txt
        ;;
    database)
        bash "$here/database.sh" > database.log 2>&1 || {
            grep -E '^FAIL[[:space:]]+github.com/multica-ai/multica/server/[[:alnum:]_/-]+' database.log |
                awk '{print $2}' >>evidence/gate.txt || true
            echo "Migration or Go tests failed"; exit 1
        }
        ;;
    policy)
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
        helm template probe source/deploy/helm/multica --set postgres.external.enabled=true \
            --set existingSecret=external-settings --set backend.config.s3Bucket=release-probe >helm.yaml
        grep -q 'name: external-settings' helm.yaml
        grep -q 'S3_BUCKET: "release-probe"' helm.yaml
        if grep -qE 'name: DATABASE_URL|name: probe-postgres' helm.yaml; then exit 1; fi
        (cd source && pnpm install --frozen-lockfile) >install.log 2>&1
        echo 'frozen install passed' >> evidence/gate.txt
        (cd source && bash "$here/tests.sh") | tee -a evidence/gate.txt
        ;;
    web)
        docker build --add-host fonts.googleapis.com:127.0.0.1 --add-host fonts.gstatic.com:127.0.0.1 \
            -f source/Dockerfile.web source >offline.log 2>&1
        ;;
    scan)
        bash "$here/tools.sh"
        bash "$here/scan.sh"
        python3 "$here/report.py" "$sha" "$count"
        ;;
esac
[[ $(git -C source rev-parse HEAD) == "$sha" ]]
git -C source diff --quiet HEAD
