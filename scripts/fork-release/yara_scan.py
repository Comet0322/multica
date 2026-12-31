"""Run the Neo23x0 signature-base YARA rules over a directory; print JSON hits.

usage: python -I yara_scan.py <signature-base-dir> <scan-dir>
"""
import glob
import json
import os
import sys

import yara

EXTERNALS = {k: "" for k in ("filename", "filepath", "extension", "filetype", "owner", "md5", "sha1", "sha256")}

rules_dir, scan_dir = sys.argv[1], sys.argv[2]
ok, skipped = {}, 0
for path in sorted(glob.glob(os.path.join(rules_dir, "yara", "*.yar"))):
    try:
        yara.compile(filepath=path, externals=EXTERNALS)
        ok[os.path.basename(path)] = path
    except yara.Error:
        skipped += 1
rules = yara.compile(filepaths=ok, externals=EXTERNALS)

hits = []
files = 0
for root, _, names in os.walk(scan_dir):
    for name in names:
        path = os.path.join(root, name)
        try:
            if os.path.getsize(path) > 50_000_000:
                raise RuntimeError("incomplete YARA coverage")
            files += 1
            matches = rules.match(
                path,
                timeout=30,
                externals={**EXTERNALS, "filename": name, "filepath": path,
                           "extension": os.path.splitext(name)[1].lower()},
            )
        except Exception:
            raise RuntimeError("incomplete YARA coverage")
        hits.extend({"rule": m.rule, "file": os.path.relpath(path, scan_dir)} for m in matches)

print(json.dumps({"rules": len(ok), "rules_skipped": skipped, "files": files, "hits": hits}))
