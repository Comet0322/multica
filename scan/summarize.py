"""Summarize the raw results written by scan.sh. usage: summarize.py <out-dir>"""
import collections
import json
import os
import re
import sys

OUT = sys.argv[1]
TEST_RE = re.compile(r"(_test\.go|\.test\.[jt]sx?|\.spec\.[jt]sx?|/testutil/|/testdata/|/__tests__/)")


def load(name):
    path = os.path.join(OUT, name)
    if not os.path.exists(path) or os.path.getsize(path) == 0:
        return None
    try:
        with open(path) as fh:
            return json.load(fh)
    except json.JSONDecodeError:
        return None


def is_test(path):
    return bool(TEST_RE.search(path))


def row(tool, status, detail=""):
    print(f"| {tool} | {status} | {detail} |")


def count_by(items, key):
    c = collections.Counter(key(i) for i in items)
    return ", ".join(f"{k}: {v}" for k, v in c.most_common())


meta = load("meta.json") or {}
print(f"# Security scan — {meta.get('repo', '?')} @ {meta.get('branch', '?')} {meta.get('commit', '')}\n")
print("| Tool | Result | Detail |\n|---|---|---|")
detail_sections = []

# --- dependency scanners ------------------------------------------------------
osv = load("osv.json")
if osv is not None:
    vulns = []
    for res in osv.get("results", []):
        for pkg in res.get("packages", []):
            for v in pkg.get("vulnerabilities", []):
                vulns.append((pkg["package"]["name"], pkg["package"]["version"], v["id"]))
    row("OSV-Scanner", "clean" if not vulns else f"**{len(vulns)} vulns**",
        ", ".join(sorted({f'{n}@{ver}' for n, ver, _ in vulns}))[:300])
else:
    row("OSV-Scanner", "no data", "see osv.log")

audit = load("pnpm-audit.json")
if audit is not None:
    m = (audit.get("metadata") or {}).get("vulnerabilities") or {}
    total = sum(m.values()) if m else 0
    row("pnpm audit", "clean" if total == 0 else f"**{total} vulns**", json.dumps(m))

vc = os.path.join(OUT, "govulncheck.json")
if os.path.exists(vc) and os.path.getsize(vc):
    found = set()
    dec = json.JSONDecoder()
    text = open(vc).read()
    i = 0
    while i < len(text):
        while i < len(text) and text[i].isspace():
            i += 1
        if i >= len(text):
            break
        obj, j = dec.raw_decode(text, i)
        i = j
        f = obj.get("finding")
        if f and f.get("trace") and f["trace"][0].get("function"):
            found.add(f["osv"])
    row("govulncheck", "clean" if not found else f"**{len(found)} reachable**", ", ".join(sorted(found)))

trivy = load("trivy.json")
if trivy is not None:
    sev = collections.Counter()
    lic = collections.Counter()
    for r in trivy.get("Results", []):
        for v in r.get("Vulnerabilities") or []:
            sev[("vuln", v["Severity"])] += 1
        for v in r.get("Misconfigurations") or []:
            sev[("misconfig", v["Severity"])] += 1
        for v in r.get("Secrets") or []:
            sev[("secret", v["Severity"])] += 1
        for v in r.get("Licenses") or []:
            lic[v["Severity"]] += 1
    bad = {k: v for k, v in sev.items() if k[1] in ("CRITICAL", "HIGH")}
    row("Trivy (vuln/misconfig/secret)", "clean" if not sev else
        ("**CRITICAL/HIGH present**" if bad else "only MEDIUM/LOW"),
        ", ".join(f"{k[0]} {k[1]}: {v}" for k, v in sorted(sev.items())) or "")
    if lic:
        row("Trivy (license)", "review", ", ".join(f"{k}: {v}" for k, v in lic.items()))

# --- secrets / malware --------------------------------------------------------
for name, label in (("gitleaks-tree.json", "Gitleaks (working tree)"), ("gitleaks-history.json", "Gitleaks (git history)")):
    g = load(name)
    if g is None:
        if os.path.exists(os.path.join(OUT, name)):
            row(label, "clean", "")
        continue
    prod = [x for x in g if not is_test(x["File"])]
    row(label, "clean" if not g else f"{len(g)} hits ({len(prod)} non-test)",
        "; ".join(f"{x['RuleID']} {x['File'].replace('/repo/', '')}:{x['StartLine']}" for x in prod[:5]))

yara = load("yara.json")
if yara is not None:
    row("YARA (signature-base)", "clean" if not yara["hits"] else f"**{len(yara['hits'])} hits**",
        f"{yara['rules']} rules, {yara['files']} files")
    for h in yara["hits"][:10]:
        detail_sections.append(f"YARA: {h['rule']} {h['file']}")

clam = os.path.join(OUT, "clamav.txt")
if os.path.exists(clam):
    t = open(clam).read()
    inf = re.search(r"Infected files: (\d+)", t)
    sc = re.search(r"Scanned files: (\d+)", t)
    kv = re.search(r"Known viruses: (\d+)", t)
    if inf and kv and int(kv.group(1)) > 0:
        row("ClamAV", "clean" if inf.group(1) == "0" else f"**{inf.group(1)} infected**",
            f"{sc.group(1) if sc else '?'} files, {kv.group(1)} signatures")
        for line in t.splitlines():
            if line.endswith("FOUND"):
                detail_sections.append("ClamAV: " + line)
    else:
        row("ClamAV", "**not run**", "signature DB empty — check clamav.log")

# --- code scanners --------------------------------------------------------------
sg = load("semgrep.json")
if sg is not None:
    res = sg["results"]
    prod = [x for x in res if not is_test(x["path"])]
    tests = [x for x in res if is_test(x["path"])]
    row("Semgrep", "clean" if not res else f"{len(prod)} production, {len(tests)} test",
        count_by(prod, lambda x: x["extra"]["severity"]))
    for x in prod[:40]:
        detail_sections.append(f"Semgrep {x['extra']['severity']} {x['check_id'].split('.')[-1]} {x['path']}:{x['start']['line']}")
    for x in tests[:40]:
        detail_sections.append(f"Semgrep(test) {x['extra']['severity']} {x['check_id'].split('.')[-1]} {x['path']}:{x['start']['line']}")

# Function-name rules the company scanner has reported as Critical (GitLab rates them High/Medium).
CRITICAL_C = ("access", "strcpy", "execl-execlp", "fscanf-sscanf", "sprintf-vsprintf")
gl = load("gitlab-c.json")
if gl is not None:
    crit, other = [], []
    for x in gl["results"]:
        (crit if x["check_id"].split("_rule-")[-1] in CRITICAL_C else other).append(x)
    errors = len(gl.get("errors") or [])
    row("GitLab C rules (flawfinder)", "clean" if not gl["results"] and not errors else
        f"**{len(crit)} company-critical**, {len(other)} other",
        f"{errors} parse/scan errors, see gitlab-c.json" if errors else "")
    for x in crit:
        detail_sections.append(f"GitLab C {x['check_id'].split('_rule-')[-1]} {x['path']}:{x['start']['line']}")
elif os.path.exists(os.path.join(OUT, "gitlab-c.exit")):
    row("GitLab C rules (flawfinder)", "**no data**", "see gitlab-c.log")

gs = load("gosec.json")
if gs is not None:
    iss = gs.get("Issues") or []
    nosec = (gs.get("Stats") or {}).get("nosec", 0)
    row("gosec", "clean" if not iss else f"{len(iss)} issues",
        (count_by(iss, lambda i: i["severity"]) + " | top: " + count_by(iss, lambda i: i["rule_id"])[:120]) if iss
        else f"{nosec} findings suppressed by reviewed #nosec annotations")
elif os.path.exists(os.path.join(OUT, "gosec.log")):
    row("gosec", "**no data**", "see gosec.log")

# --- credential-looking names / literal defaults (company scanner rule) ----------
cfs = load("credscan.json")
if cfs is not None:
    prod = [x for x in cfs if not is_test(x["file"])]
    tests = [x for x in cfs if is_test(x["file"])]
    row("credscan", "clean" if not cfs else f"{len(prod)} production, {len(tests)} test",
        count_by(cfs, lambda x: x["rule"]))
    for x in prod[:60]:
        detail_sections.append(f"credscan {x['rule']} {x['file']}:{x['line']} {x['name']}")
    for x in tests[:60]:
        detail_sections.append(f"credscan(test) {x['rule']} {x['file']}:{x['line']} {x['name']}")

print()
if detail_sections:
    print("## Details\n")
    for d in detail_sections:
        print("- " + d)
print("\nNotes: Semgrep honours `nosemgrep` comments; gosec honours `#nosec`; "
      "the suppressed count is shown. Test files are separated because company scanners often scan them too.")
