#!/usr/bin/env python3
"""Full security scan of the final commit and the rules for passing it.

usage: gate.py <repo> <scan-out-dir> <gate.json>
"""
import os
import re
import sys

import common
import scanners

SCAN = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "scan")
# The versions scan/accepted-rules.txt was reviewed against. Newer analyzers add rules and
# matches nobody has looked at, so moving these is a review of the list, not a side effect of a run.
SEMGREP = "1.189.0"
GOSEC = "v2.29.0"


def install_analyzers():
    # Before scan.sh, which would build them with the project's older Go.
    if not os.path.exists(scanners.GOVULNCHECK):
        scanners.install_govulncheck()
    venv = os.path.join(scanners.TOOLS, "semgrep-venv")
    if not os.path.exists(os.path.join(venv, "bin", "semgrep")):
        common.sh(["python3", "-m", "venv", venv])
        common.sh([os.path.join(venv, "bin", "pip"), "-q", "install", f"semgrep=={SEMGREP}"])
    if not os.path.exists(os.path.expanduser("~/go/bin/gosec")):
        common.sh(["go", "install", f"github.com/securego/gosec/v2/cmd/gosec@{GOSEC}"], env={"GOTOOLCHAIN": "auto"})


def blocking(advisory):
    return scanners.RANK[advisory["severity"]] >= scanners.RANK["high"]


def run(repo, out, result_path, scan=True):
    result = {"blocked": [], "advisories": [], "new_rules": "", "sha": common.git(repo, "rev-parse", "HEAD").stdout.strip()}
    common.git(repo, "branch", "-qf", "candidate", "HEAD")
    if scan:
        install_analyzers()
        common.sh(["bash", os.path.join(SCAN, "scan.sh"), os.path.abspath(repo), "--branch", "candidate",
                   "--skip", "gitleaks", "--out", os.path.abspath(out)], check=False)

    def raw(name):
        path = os.path.join(out, name)
        if not os.path.exists(path) or not os.path.getsize(path):
            result["blocked"].append(f"掃描工具沒有產出結果：{name}")
            return None
        if name.endswith(".txt") or name == "govulncheck.json":  # govulncheck writes a JSON stream
            with open(path, errors="replace") as fh:
                return fh.read()
        return common.read_json(path)

    semgrep, gosec, cred, yara, clam = (raw(n) for n in
                                        ("semgrep.json", "gosec.json", "credscan.json", "yara.json", "clamav.txt"))
    raw("trivy.json"), raw("osv.json"), raw("pnpm-audit.json"), raw("govulncheck.json")
    if semgrep and any("Timeout" in str(e.get("type")) for e in semgrep.get("errors", [])):
        result["blocked"].append("Semgrep 有檔案掃描逾時，結果不完整")
    if semgrep is not None and gosec is not None:
        p = common.sh(["python3", os.path.join(SCAN, "new-rules.py"), out, os.path.join(SCAN, "accepted-rules.txt")],
                      check=False)
        result["new_rules"] = p.stdout
        if p.returncode:
            result["blocked"].append("程式碼掃描出現清單以外的新規則，需要人看過")
    for hit in cred or []:
        result["blocked"].append(f"像密碼的名稱或預設值：{hit['file']}:{hit['line']} {hit.get('name', '')}")
    for hit in (yara or {}).get("hits", []):
        result["blocked"].append(f"惡意程式特徵比對命中：{hit['file']}（{hit['rule']}）")
    if clam is not None:
        infected, known = (re.search(rf"{label}: (\d+)", clam) for label in ("Infected files", "Known viruses"))
        if not infected or not known or int(known.group(1)) == 0:
            result["blocked"].append("防毒掃描沒有正常執行")
        elif int(infected.group(1)):
            result["blocked"].append(f"防毒掃描發現 {infected.group(1)} 個受感染檔案")
    try:
        findings = scanners.scan(repo)
        result["advisories"] = [scanners.public(r) for r in findings.values()]
    except Exception as error:
        result["blocked"].append(f"相依套件掃描失敗：{error}"[:500])
    report = os.path.join(out, "report.md")
    if os.path.exists(report):
        with open(report) as fh:
            result["table"] = fh.read().split("## Details")[0]
    result["ok"] = not result["blocked"] and not any(map(blocking, result["advisories"]))
    common.write_json(result_path, result)
    return result


if __name__ == "__main__":
    run(*sys.argv[1:4])
