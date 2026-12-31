#!/usr/bin/env bash
set -euo pipefail
# pnpm 10 may skip age/provenance for existing resolutions. Use an independent,
# frozen verification copy with the same overrides and patches in pnpm 12 syntax.
git -C "$1" checkout-index -a --prefix="$2/"
cd "$2"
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
python3 - "$1/pnpm-lock.yaml" <<'PY'
import sys
from pathlib import Path
import yaml

source = yaml.safe_load(Path(sys.argv[1]).read_text())
checked = yaml.safe_load(Path("pnpm-lock.yaml").read_text())
# pnpm 12 stores the hash directly. The unchanged manifest still maps each
# patch to its path and pnpm verifies those patches during the frozen check.
if "patchedDependencies" in source:
    source["patchedDependencies"] = {name: patch["hash"] for name, patch in source["patchedDependencies"].items()}
if source != checked:
    raise SystemExit("Policy verification changed the resolved lockfile")
PY
