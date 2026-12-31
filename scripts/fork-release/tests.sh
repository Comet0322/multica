#!/usr/bin/env bash
set -eu
export CI=true TURBO_CONCURRENCY=2 VITEST_MAX_WORKERS=3 NEXT_TELEMETRY_DISABLED=1
fail=0
check() {
    local name=$1
    shift
    if "$@" >"../$name.log" 2>&1; then
        echo "$name passed"
    else
        echo "$name failed"
        # Only emit relative test filenames, never assertions or captured output.
        sed -nE 's|^[[:space:]]*FAIL[[:space:]]+([a-zA-Z0-9_./-]+\.test\.[jt]sx?)[[:space:]].*|\1|p' \
            "../$name.log" | sort -u | head -50
        fail=1
    fi
}
check typecheck pnpm typecheck
check lint pnpm lint
for p in core ui web views; do check "$p" pnpm --filter "@multica/$p" test; done
if [[ -d apps/mobile ]]; then
    for task in typecheck lint test; do check "mobile-$task" pnpm --filter @multica/mobile "$task"; done
fi
check scripts pnpm test:scripts
for f in scripts/*.test.sh; do check "${f##*/}" bash "$f"; done
exit "$fail"
