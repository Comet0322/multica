#!/usr/bin/env bash
# Reproduce reviewed fixes only. Never add a trust exclusion or resolve a major automatically.
set -euo pipefail
cd source
[[ $(pnpm -v) == 10.28.2 ]]
pnpm install --lockfile-only --no-frozen-lockfile --ignore-scripts
git diff --exit-code --quiet
# pnpm 10 may skip age/provenance for existing resolutions. Use an independent,
# frozen verification copy with the same overrides and patches in pnpm 12 syntax.
git checkout-index -a --prefix="$(dirname "$PWD")/policy/"
cd ../policy
python3 - <<'PY'
import json, yaml
from pathlib import Path
p = Path("package.json")
w = Path("pnpm-workspace.yaml")
package = json.loads(p.read_text())
settings = yaml.safe_load(w.read_text())
if (settings["minimumReleaseAge"] != 10080 or settings["trustPolicy"] != "no-downgrade"
        or settings.get("trustPolicyExclude", []) not in ([], ["@expo/config-plugins@57.0.10"])
        or "minimumReleaseAgeExclude" in settings or not settings["blockExoticSubdeps"]
        or "min-release-age=7" not in Path(".npmrc").read_text().splitlines()):
    raise SystemExit("Unexpected supply-chain policy")
del package["packageManager"]
options = package.pop("pnpm")
del options["onlyBuiltDependencies"]
if set(options) != {"overrides", "patchedDependencies"}:
    raise SystemExit("Review changed pnpm settings")
w.write_text(w.read_text() + "\n" + yaml.safe_dump(options))
p.write_text(json.dumps(package))
PY
[[ $(pnpm -v) == 12.9.1 ]]
pnpm install --lockfile-only --frozen-lockfile --ignore-scripts --no-trust-lockfile
cmp pnpm-lock.yaml ../source/pnpm-lock.yaml
