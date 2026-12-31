#!/usr/bin/env bash
set -euo pipefail
# Work only on the disposable detached checkout. Never accept ours/theirs.
[[ $1 =~ ^[a-f0-9]{40}$ ]]
if ! git cherry-pick --no-commit "$1" >../pick.log 2>&1; then
    git diff --name-only --diff-filter=U >../conflicts
    echo "Conflict at $1. Inspect conflicts locally and supply a reviewed patch."
    exit 1
fi
