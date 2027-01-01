#!/usr/bin/env bash
# Full security scan of a git repository. Usage:
#   scan.sh [repo-path] [--out DIR] [--branch NAME] [--base REF] [--skip clamav,yara,...]
# Scans a clean snapshot (tracked + non-ignored files only), so node_modules and
# build output never pollute the results. Prints a summary and writes raw JSON +
# report.md under --out.
set -u

REPO=$(pwd)
OUT=""
BRANCH=""
SKIP=","
BASE=""   # with --base REF, credscan only reports files changed since REF (merge-base)
while [ "$#" -gt 0 ]; do
  case "$1" in
    --out) OUT=$2; shift 2 ;;
    --branch) BRANCH=$2; shift 2 ;;
    --skip) SKIP=",$2,"; shift 2 ;;
    --base) BASE=$2; shift 2 ;;
    -h|--help) sed -n 2,6p "$0"; exit 0 ;;
    *) REPO=$(cd "$1" && pwd); shift ;;
  esac
done

HERE=$(cd "$(dirname "$0")" && pwd)
TOOLS="${SECURITY_SCAN_HOME:-$HOME/.cache/security-scan}"
OUT=${OUT:-$TOOLS/runs/$(date +%Y%m%d-%H%M%S)}
SNAP="$OUT/snap"        # working-tree snapshot
HIST="$OUT/hist"        # full-history clone (gitleaks history scan)
mkdir -p "$OUT" "$TOOLS"
skip() { case "$SKIP" in *",$1,"*) return 0;; esac; return 1; }
log() { printf '\n== %s ==\n' "$*"; }

# ---- snapshot ---------------------------------------------------------------
log "snapshot"
mkdir -p "$SNAP"
if [ -n "$BRANCH" ]; then
  # a named branch: scan exactly what is committed there
  git -C "$REPO" clone -q --no-local --branch "$BRANCH" --single-branch "$REPO" "$HIST" || exit 1
  (cd "$HIST" && git ls-files -z | xargs -0 cp --parents -t "$SNAP")
else
  # current checkout: uncommitted work counts, so copy from the live tree
  git -C "$REPO" clone -q --no-local "$REPO" "$HIST" || exit 1
  (cd "$REPO" && git ls-files -co --exclude-standard -z | xargs -0 cp --parents -t "$SNAP" 2>/dev/null)
fi
echo "snapshot: $(find "$SNAP" -type f | wc -l) files; history commits: $(git -C "$HIST" rev-list --count HEAD 2>/dev/null)"
META_SRC=$REPO; [ -n "$BRANCH" ] && META_SRC=$HIST   # report what was scanned, not the caller's checkout
echo "{\"repo\":\"$REPO\",\"commit\":\"$(git -C "$META_SRC" rev-parse --short HEAD)\",\"branch\":\"${BRANCH:-$(git -C "$REPO" branch --show-current)}\"}" > "$OUT/meta.json"

# ---- tool setup (idempotent) --------------------------------------------------
GOVER=""
[ -f "$SNAP/server/go.mod" ] && GOVER=$(awk '/^go /{print $2; exit}' "$SNAP/server/go.mod")
[ -n "$GOVER" ] && export GOTOOLCHAIN="go$GOVER"
export EIO_BACKEND=posix   # semgrep: avoid io_uring ENOMEM in constrained envs

if { ! skip semgrep || ! skip gitlab-c; } && [ ! -x "$TOOLS/semgrep-venv/bin/semgrep" ]; then
  log "install semgrep"; python3 -m venv "$TOOLS/semgrep-venv" && "$TOOLS/semgrep-venv/bin/pip" -q install semgrep
fi
if ! skip yara && [ ! -x "$TOOLS/yara-venv/bin/python" ]; then
  log "install yara"; python3 -m venv "$TOOLS/yara-venv" && "$TOOLS/yara-venv/bin/pip" -q install yara-python
fi
if ! skip yara && [ ! -d "$TOOLS/signature-base" ]; then
  git clone -q --depth 1 https://github.com/Neo23x0/signature-base.git "$TOOLS/signature-base"
elif ! skip yara; then git -C "$TOOLS/signature-base" pull -q --ff-only 2>/dev/null || true
fi
if ! skip gitlab-c && [ ! -d "$TOOLS/sast-rules" ]; then
  git clone -q --depth 1 https://gitlab.com/gitlab-org/security-products/sast-rules.git "$TOOLS/sast-rules"
elif ! skip gitlab-c; then git -C "$TOOLS/sast-rules" pull -q --ff-only 2>/dev/null || true
fi
if [ -d "$SNAP/server" ]; then
  [ -x "$HOME/go/bin/gosec" ] || go install github.com/securego/gosec/v2/cmd/gosec@latest
  [ -x "$HOME/go/bin/govulncheck" ] || go install golang.org/x/vuln/cmd/govulncheck@latest
fi
mkdir -p "$TOOLS/trivy-cache" "$TOOLS/clamdb"; chmod 777 "$TOOLS/clamdb"

# ---- scanners (independent ones run in parallel) --------------------------------
pids=()
run_bg() { local name=$1; shift; ( "$@" > "$OUT/$name.log" 2>&1; echo "$?" > "$OUT/$name.exit" ) & pids+=($!); }

semgrep_scan() {
  # The default per-rule timeout is short; large files then skip taint rules
  # (gin/gorilla/grpc-tainted-url-host, tainted-sql-string) without reporting a
  # finding, so a "clean" result can be incomplete. --timeout-threshold 0 keeps
  # a file in play no matter how many rules time out. Override with
  # SEMGREP_TIMEOUT=<seconds>.
  cd "$SNAP" && "$TOOLS/semgrep-venv/bin/semgrep" scan \
    --config p/default --config p/security-audit --config p/golang --config p/typescript \
    --config p/secrets --config p/dockerfile --metrics=off \
    --timeout "${SEMGREP_TIMEOUT:-900}" --timeout-threshold 0 \
    --json -o "$OUT/semgrep.json" --quiet
}
# GitLab SAST's flawfinder.* rules for C/C++; the p/* packs above do not include them.
gitlab_c_scan() {
  cd "$SNAP" && "$TOOLS/semgrep-venv/bin/semgrep" scan --config "$TOOLS/sast-rules/c" --metrics=off \
    --timeout "${SEMGREP_TIMEOUT:-900}" --timeout-threshold 0 \
    --json -o "$OUT/gitlab-c.json" --quiet
}
trivy_scan() {
  docker run --rm -v "$SNAP":/src -v "$TOOLS/trivy-cache":/root/.cache aquasec/trivy:latest fs \
    --scanners vuln,misconfig,secret,license --skip-dirs node_modules --format json \
    --output /dev/stdout /src > "$OUT/trivy.json"
}
osv_scan() {
  local args=()
  for f in $(cd "$SNAP" && find . -name pnpm-lock.yaml -o -name package-lock.yaml -o -name yarn.lock -o -name go.mod | grep -v node_modules); do args+=("--lockfile=/src/${f#./}"); done
  docker run --rm -v "$SNAP":/src ghcr.io/google/osv-scanner:latest scan source --format json "${args[@]}" > "$OUT/osv.json"
}
gitleaks_scan() {
  docker run --rm -v "$SNAP":/repo -v "$OUT":/out zricethezav/gitleaks:latest detect --source /repo --no-git \
    --report-format json --report-path /out/gitleaks-tree.json --no-banner
  docker run --rm -v "$HIST":/repo -v "$OUT":/out zricethezav/gitleaks:latest detect --source /repo \
    --report-format json --report-path /out/gitleaks-history.json --no-banner
}
yara_scan() { "$TOOLS/yara-venv/bin/python" -I "$HERE/yara_scan.py" "$TOOLS/signature-base" "$SNAP" > "$OUT/yara.json"; }
clamav_scan() {
  docker run --rm -u 0 -v "$TOOLS/clamdb":/var/lib/clamav --entrypoint freshclam clamav/clamav:stable
  docker run --rm -u 0 -v "$TOOLS/clamdb":/var/lib/clamav -v "$SNAP":/scan:ro --entrypoint clamscan \
    clamav/clamav:stable -r -i --max-filesize=200M --max-scansize=1000M /scan > "$OUT/clamav.txt"
}

skip semgrep  || run_bg semgrep  semgrep_scan
skip gitlab-c || run_bg gitlab-c gitlab_c_scan
skip trivy    || run_bg trivy    trivy_scan
skip osv      || run_bg osv      osv_scan
skip gitleaks || run_bg gitleaks gitleaks_scan
skip yara     || run_bg yara     yara_scan
skip clamav   || run_bg clamav   clamav_scan

# Go-native tools use the local toolchain/module cache; run them in the foreground.
if [ -d "$SNAP/server" ]; then
  if ! skip gosec; then
    log "gosec"
    # stdout, not -out: gosec writes no file at all when it finds nothing
    (cd "$SNAP/server" && "$HOME/go/bin/gosec" -fmt=json -exclude-generated -exclude-dir=pkg/db ./... ) > "$OUT/gosec.json" 2> "$OUT/gosec.log"
  fi
  if ! skip govulncheck; then
    log "govulncheck"
    (cd "$SNAP/server" && "$HOME/go/bin/govulncheck" -json ./... ) > "$OUT/govulncheck.json" 2> "$OUT/govulncheck.log"
  fi
fi
if ! skip pnpm-audit && [ -f "$SNAP/pnpm-lock.yaml" ]; then
  log "pnpm audit"
  (cd "$SNAP" && pnpm audit --json) > "$OUT/pnpm-audit.json" 2> "$OUT/pnpm-audit.log"
fi

# Credential-looking names: the company scanner reads any string variable named
# token/secret/password/... as a hard-coded credential, and a literal default for
# one as a leak. credscan (Go, type-aware) and credscan_text.py (everything else).
if ! skip credscan; then
  log "credscan"
  CS="$HERE/credscan"
  [ -x "$CS/credscan" ] || (cd "$CS" && go build -o credscan . ) 2>"$OUT/credscan.log"
  for gm in $(cd "$SNAP" && find . -name go.mod -not -path '*/node_modules/*' -printf '%h\n'); do
    (cd "$SNAP/$gm" && "$CS/credscan" -dir . -json "$OUT/credscan-go-$(echo "$gm" | tr '/.' '__').json" ./... >/dev/null 2>>"$OUT/credscan.log")
  done
  python3 "$HERE/credscan_text.py" "$SNAP" --json "$OUT/credscan-text.json" >/dev/null
  # merge into repo-relative paths; with --base keep only files changed since the merge-base
  git -C "$REPO" diff --name-only "$(git -C "$REPO" merge-base HEAD "${BASE:-HEAD}")" > "$OUT/credscan-changed.txt" 2>/dev/null
  python3 - "$OUT" "${BASE:+1}" <<'PY'
import glob, json, os, sys
out, only_changed = sys.argv[1], sys.argv[2]
changed = set(open(os.path.join(out, "credscan-changed.txt")).read().split())
res = []
for f in glob.glob(os.path.join(out, "credscan-go-*.json")):
    mod = os.path.basename(f)[len("credscan-go-"):-5]
    snap = os.path.join(out, "snap")
    # module dir was encoded with '/' and '.' -> '_'; recover it from go.mod locations
    for d, _, fs in os.walk(snap):
        if "go.mod" in fs and os.path.relpath(d, snap).replace("/", "_").replace(".", "_") == mod:
            prefix = os.path.relpath(d, snap)
            break
    else:
        prefix = "."
    for x in json.load(open(f)) or []:
        x["file"] = os.path.normpath(os.path.join(prefix, x["file"]))
        res.append(x)
tf = os.path.join(out, "credscan-text.json")
if os.path.exists(tf):
    res += json.load(open(tf)) or []
if only_changed:
    res = [x for x in res if x["file"] in changed]
json.dump(res, open(os.path.join(out, "credscan.json"), "w"), indent=1)
PY
fi

log "waiting for parallel scanners"
for p in "${pids[@]}"; do wait "$p"; done

python3 "$HERE/summarize.py" "$OUT" | tee "$OUT/report.md"
echo; echo "raw results: $OUT"
