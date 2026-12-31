#!/usr/bin/env python3
"""Text pass of the credential-name scan for everything credscan (Go) does not
read: shell, Dockerfile, YAML, Python, TypeScript/JavaScript, .env style files.

CRED-DEFAULT: a variable or key whose name contains token, secret, password,
credential, apikey or bearer given a hard-coded literal value (non-empty string). Environment-variable *names* in a value position are not flagged; only
the name on the left of '=' or ':'. Literal values are never printed.

Usage: credscan_text.py ROOT [--json out.json]   (exit 1 when there are findings)
"""
import json, os, re, sys

NAME = r"[A-Za-z_]?[A-Za-z0-9_.-]*(?:token|secret|passw(?:or)?d|pwd|credential|api_?key|bearer)[A-Za-z0-9_.-]*"
# NAME = "x"  NAME: "x"  NAME=x  (ARG/ENV/export/const/let/var prefixes allowed)
PAT = re.compile(r"(?i)^\s*(?:export\s+|ARG\s+|ENV\s+|const\s+|let\s+|var\s+|- )?(" + NAME + r")\s*(?:=|:)\s*(?:\"[^\"]*\"|'[^']*'|[^\s#{$][^\s#]*|)\s*(?:#.*)?$")
EXT = {".sh", ".bash", ".py", ".ts", ".tsx", ".js", ".mjs", ".yaml", ".yml", ".env", ".toml", ".ini", ".cfg", ".json"}
NAMES = {"Dockerfile", ".env"}
SKIP_DIRS = {".git", "node_modules", ".next", "vendor", "dist", "build"}


# Names that merely mention a credential word (a URL, file, env-var name, prefix, CSS class, ...).
NAME_BENIGN = re.compile(r"(url|uri|file|path|dir|directory|env|prefix|suffix|class|style|name|kind|keys|docs|label|probe|source|sources|tokens|id|type|status)$|^(credentials?|id-token|github-token|branch_token)$", re.I)
VALUE_BENIGN = re.compile(r"^(https?://\S+|#[0-9a-fA-F]{3,8}|[A-Z][A-Z0-9_]{2,}|read|write|none|\\u[0-9a-fA-F]{4}|\{\{.*\}\}|[./~].*)$")

CODE_EXT = {".ts", ".tsx", ".js", ".mjs", ".json", ".py"}

def is_hardcoded(rhs, ext, base, name=""):
    """True only for a literal secret-looking value: a non-empty quoted string with no
    interpolation, or (in shell/YAML/Dockerfile/.env/INI) a bare non-reference value.
    Types, numbers, booleans, empty strings, identifiers and ${...} references are not hard-coded."""
    if not rhs:
        return False
    m = re.fullmatch(r"([\"'])(.*)\1", rhs)
    if m:
        v = m.group(2)
        if NAME_BENIGN.search(name) or VALUE_BENIGN.match(v):
            return False
        return bool(v) and "${" not in v and not re.fullmatch(r"\$\{?[A-Za-z_][A-Za-z0-9_]*\}?", v) and "$(" not in v and not v.startswith("$")
    if "`" in rhs or NAME_BENIGN.search(name) or VALUE_BENIGN.match(rhs):
        return False
    if ext in CODE_EXT:
        return False
    if rhs.lower() in ("true", "false", "null", "~") or rhs.startswith(("$", "{", "[", "<", "*", "&", "!")) or "secretKeyRef" in rhs or "valueFrom" in rhs:
        return False
    return not re.fullmatch(r"[0-9.]+", rhs)

def wanted(fn):
    base = os.path.basename(fn)
    if base in NAMES or base.startswith("Dockerfile") or base.startswith(".env"):
        return True
    return os.path.splitext(base)[1] in EXT

def scan(root):
    out = []
    for d, dirs, files in os.walk(root):
        dirs[:] = [x for x in dirs if x not in SKIP_DIRS]
        for f in files:
            p = os.path.join(d, f)
            if not wanted(p):
                continue
            try:
                lines = open(p, encoding="utf-8").read().splitlines()
            except Exception:
                continue
            for i, line in enumerate(lines, 1):
                m = PAT.match(line)
                if not m:
                    continue
                rhs = line[m.end(1):].lstrip()[1:].strip()
                rhs = re.sub(r"\s+#.*$", "", rhs).rstrip(",;").strip()
                if is_hardcoded(rhs, os.path.splitext(p)[1].lower(), os.path.basename(p), m.group(1)):
                    out.append({"rule": "CRED-DEFAULT", "file": os.path.relpath(p, root), "line": i, "name": m.group(1), "kind": "text"})
    return out

if __name__ == "__main__":
    root = sys.argv[1]
    finds = scan(root)
    for f in finds:
        print(f"{f['rule']} {f['file']}:{f['line']} {f['name']} text")
    if "--json" in sys.argv:
        json.dump(finds, open(sys.argv[sys.argv.index("--json") + 1], "w"), indent=1)
    print(f"credscan_text: {len(finds)} findings")
    sys.exit(1 if finds else 0)
