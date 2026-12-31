#!/usr/bin/env bash
# Run in a fresh run directory. No scanner can choose the policy or submit a report.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
out=$PWD/raw
cache=$PWD/tools
export EIO_BACKEND=posix
mkdir -p "$out" "$cache/clamdb" "$cache/trivy-cache"
chmod 777 "$cache/clamdb"
(cd "$cache" && sha256sum -c "$here/packs.sha256")
[[ $(git -C "$cache/signature-base" rev-parse HEAD) == 1e703c529e2cad86c564aed3b973f7b5ffcdcc32 ]]
[[ $(git -C "$cache/sast-rules" rev-parse HEAD) == 33f1b38cd66c74655cf5b12fc0e3dec303804fb9 ]]
git -C source checkout-index -a --prefix="$PWD/snap/"
git -C source rev-parse HEAD > "$out/commit"
cd snap
run() {
    local key=$1
    shift
    local rc=0
    "$@" >"$out/$key.json" 2>"$out/$key.log" || rc=$?
    echo "$rc" >"$out/$key.exit"
}
clam() {
    local image=clamav/clamav@sha256:cc5dfc094ba3afcec914ce00a860e9263d24ac6625131fc69c943cdd2bae5f56
    docker run --rm -u 0 -v "$cache/clamdb:/var/lib/clamav" --entrypoint freshclam "$image" >&2 || return
    docker run --rm -u 0 -v "$cache/clamdb:/var/lib/clamav" -v "$PWD:/scan:ro" --entrypoint clamscan "$image" -r -i --max-filesize=200M --max-scansize=1000M --exclude-dir='^/scan/.git$' /scan
}
semgrep() {
    "$cache/semgrep-venv/bin/semgrep" scan --jobs 2 --metrics=off --timeout 900 --timeout-threshold 0 --no-rewrite-rule-ids --json --quiet "$@"
}
server() { (cd server && "$@"); }
run clamav clam &
run osv docker run --rm -v "$PWD:/src:ro" ghcr.io/google/osv-scanner@sha256:a70ffffc2bfd33482953e5d6b64c6fcdb30239717a07b0f0d3ab2859ce3e4cde scan source --format json --lockfile=/src/pnpm-lock.yaml --lockfile=/src/server/go.mod --lockfile=/src/scripts/credscan/go.mod &
run trivy docker run --rm -v "$PWD:/src:ro" -v "$cache/trivy-cache:/root/.cache" aquasec/trivy@sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36 fs --scanners vuln,misconfig,secret,license --format json --output /dev/stdout /src &
run yara "$cache/yara-venv/bin/python" -I "$here/yara_scan.py" "$cache/signature-base" "$PWD" &
args=()
for f in "$cache"/packs/*.yaml; do args+=(--config "$f"); done
run semgrep semgrep "${args[@]}" &
if [[ ${FORK_SCAN_PROFILE:-} == v0.19.2 ]]; then
    rendered=$out/helm
    mkdir -p "$rendered"
    helm lint deploy/helm/multica >"$out/helm-lint.log"
    helm template multica deploy/helm/multica --namespace multica >"$rendered/default.yaml"
    settings=(
        --set postgres.external.enabled=true
        --set collab.enabled=true
        --set collab.networkPolicy.enabled=true
        --set backend.serviceAccount.create=true
    )
    helm template multica deploy/helm/multica --namespace multica "${settings[@]}" >"$rendered/external.yaml"
    run helm-semgrep semgrep "${args[@]}" "$rendered" &
fi
run gitlab-c semgrep --config "$cache/sast-rules/c"
run gosec server "$cache/bin/gosec" -fmt=json -exclude-generated -exclude-dir=pkg/db ./...
run govulncheck server "$cache/bin/govulncheck" -json ./...
builder=$(sed -nE 's/^FROM golang:(1\.[0-9]+\.[0-9]+)-alpine[^ ]* AS builder$/\1/p' Dockerfile)
if [[ $builder =~ ^1\.[0-9]+\.[0-9]+$ ]]; then
    run govulncheck-builder server env GOTOOLCHAIN="go$builder" "$cache/bin/govulncheck" -json ./... &
fi
run pnpm-audit pnpm audit --json
run text python3 -I "$here/credscan_text.py" . --json "$out/text-results.json"
for module in server scripts/credscan; do
    run "${module##*/}" "$cache/bin/credscan" -dir "$module" ./...
done
wait
