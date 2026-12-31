#!/usr/bin/env bash
# Reproduce reviewed fixes only. Never add a trust exclusion or resolve a major automatically.
set -euo pipefail
cd source
[[ $(pnpm -v) == 10.28.2 ]]
pnpm install --lockfile-only --no-frozen-lockfile --ignore-scripts
git diff --exit-code --quiet
bash "$(dirname "$0")/check_lock_policy.sh" "$PWD" "$(dirname "$PWD")/policy"
