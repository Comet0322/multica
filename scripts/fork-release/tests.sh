#!/usr/bin/env bash
set -eu
export CI=true TURBO_CONCURRENCY=2 VITEST_MAX_WORKERS=3 NEXT_TELEMETRY_DISABLED=1
fail=0
check() {
    local name=$1
    shift
    if "$@" >"../$name.log" 2>&1; then echo "$name passed"; else echo "$name failed"; fail=1; fi
}
check typecheck pnpm typecheck
check lint pnpm lint
for p in core ui web views; do check "$p" pnpm --filter "@multica/$p" test; done
for task in typecheck lint test; do check "mobile-$task" pnpm --filter @multica/mobile "$task"; done
check scripts pnpm test:scripts
for f in scripts/*.test.sh; do check "${f##*/}" bash "$f"; done
exit "$fail"
