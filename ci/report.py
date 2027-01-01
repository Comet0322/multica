#!/usr/bin/env python3
"""Decide pass or fail and write the report for the owner.

usage: report.py <candidate-dir> <results-dir> <out-dir> [repo]

Writes report.md (plain Traditional Chinese) and report.json. A missing result
counts as a failure, never as a pass.
"""
import glob
import os
import sys

import common
import scanners

LEGS = {"js": "前端檢查（型別、lint、單元測試、文件網站）", "go": "後端測試（含資料庫）",
        "web": "離線建置網頁並安裝到 Kubernetes（kind）"}
SEVERITY = {"critical": "嚴重", "high": "高", "moderate": "中", "low": "低", "unrated": "未評級"}
FEATURES = {
    "apps/web": ("網頁版", "使用者就沒有網頁介面可用，等於整個產品停用"),
    "apps/collab": ("多人即時協作編輯", "多人不能同時編輯同一份內容，其他功能照常"),
    "apps/docs": ("說明文件網站", "線上說明文件消失，產品本身照常運作"),
    "apps/storybook": ("開發者用的元件展示頁", "只影響開發者，使用者沒有感覺"),
    "packages/core": ("網頁的資料與登入邏輯", "網頁版無法運作"),
    "packages/views": ("網頁的主要畫面", "網頁版無法運作"),
    "packages/ui": ("網頁的按鈕、表單等介面元件", "網頁版無法運作"),
    "packages/ee": ("企業版附加功能", "企業版功能消失，基本功能照常"),
    "packages/eslint-config": ("開發時的程式檢查工具", "只影響開發者，使用者沒有感覺"),
    ".": ("建置與測試工具", "只影響開發流程，使用者沒有感覺"),
    "server": ("後端伺服器", "整個產品停用"),
}


def features(workspaces):
    rows = [FEATURES.get(w, (w, "需要工程師判斷")) for w in workspaces]
    if not rows:
        return "無法從依賴關係判斷，需要工程師確認", "需要工程師判斷"
    return "、".join(r[0] for r in rows), "；".join(dict.fromkeys(r[1] for r in rows))


def item(title, risk, tried, used_by):
    used, lost = features(used_by)
    return {"title": title, "risk": risk, "tried": tried, "used_by": used, "if_removed": lost}


def unresolved(replay, plan, results, gate, missing):
    blocking, notes = [], []
    for commit in replay["commits"]:
        if commit["status"] != "conflict":
            continue
        dependency_only = all(os.path.basename(f) in ("package.json", "pnpm-workspace.yaml", "pnpm-lock.yaml")
                              for f in commit["files"])
        row = {"title": f"修補提交套不上：{commit['subject']}（{commit['sha']}）",
               "risk": "相依版本調整，以最後的漏洞掃描結果為準" if dependency_only else "這個安全修補沒有帶到新版本",
               "tried": "自動套用時和上游新版的改動衝突，檔案：" + "、".join(commit["files"]),
               "used_by": "、".join(commit["files"]), "if_removed": "不是可以移除的功能，需要工程師手動合併"}
        (notes if dependency_only else blocking).append(row)
    for name in replay.get("patch_failed", []):
        blocking.append({"title": f"預先準備的修改套不上：{name}", "risk": "相關檢查或掃描可能因此失敗",
                         "tried": "上游改過這個檔案", "used_by": name, "if_removed": "需要工程師手動調整"})
    if replay.get("rename_error"):
        blocking.append({"title": "像密碼的變數名稱無法自動改名", "risk": "公司掃描會把它當成寫死的密碼",
                         "tried": "自動改名後無法編譯：" + replay["rename_error"][-300:], "used_by": "後端伺服器",
                         "if_removed": "需要工程師手動改名"})
    final = {(a["name"], a["severity"]): a for a in gate.get("advisories", [])} if gate else {}
    tried = {}
    for culprit in (plan or {}).get("culprits", []):
        name = culprit["op"].split(":", 1)[1].rsplit("@", 1)[0]
        tried.setdefault(name, []).append(
            f"升級後「{'、'.join(culprit['units'])}」失敗（試了 {len(culprit['tried'])} 種做法）：{culprit['detail'][:300]}")
    for skipped in (plan or {}).get("skipped", []):
        tried.setdefault(skipped["name"], []).append(skipped["reason"])
    used = {}
    for row in (plan or {}).get("ops", []) + (plan or {}).get("skipped", []):
        used.setdefault(row["name"], set()).update(row.get("used_by") or [])
    seen = set()
    for (name, severity), advisory in sorted(final.items()):
        if name in seen:
            continue
        seen.add(name)
        workspaces = sorted(used.get(name, set())) or (["server"] if advisory["eco"] == "go" else [])
        versions = "、".join(sorted({a["version"] for a in gate["advisories"] if a["name"] == name}))
        row = item(f"套件 {name} {versions}（{', '.join(advisory['ids'][:3])}）", SEVERITY[severity],
                   "；".join(tried.get(name, [])) or "掃描在最後一輪仍然回報，沒有可自動套用的做法", workspaces)
        (blocking if scanners.RANK[severity] >= scanners.RANK["high"] else notes).append(row)
    for leg, title in LEGS.items():
        result = results.get(leg)
        if not result:
            blocking.append({"title": f"{title}沒有完成", "risk": "沒有測過，不能算通過", "tried": "這個工作中斷或沒有回傳結果",
                             "used_by": title, "if_removed": "不適用"})
            continue
        for unit, detail in result["failed"].items():
            why = "沒有任何升級時也失敗，問題在上游新版或修補提交本身" if unit in result["base_failed"] else "找不出單一造成的套件"
            blocking.append({"title": f"{title}失敗：{unit}", "risk": "功能可能壞掉", "tried": why + "。" + detail[:600],
                             "used_by": title, "if_removed": "需要工程師判斷"})
    for reason in (gate or {}).get("blocked", []):
        blocking.append({"title": reason, "risk": "公司掃描可能擋下", "tried": (gate.get("new_rules") or "")[:600] or "—",
                         "used_by": "見上", "if_removed": "需要人判斷"})
    for stage in missing:
        blocking.append({"title": f"{stage}沒有完成", "risk": "沒有結果，不能算通過", "tried": "請看這次執行的紀錄",
                         "used_by": stage, "if_removed": "不適用"})
    return blocking, notes


def markdown(data):
    head = "全部通過" if data["passed"] else "沒有全部通過，需要人處理"
    lines = [f"# Multica {data['target']} 升級結果：{head}", "",
             f"- 來源修補分支：`{data.get('source')}`", f"- 候選版本：`{data.get('sha')}`",
             f"- 自動套上的修補提交：{data['replayed']} 個", f"- 自動升級的套件：{len(data['upgraded'])} 個", ""]
    for title, rows in (("需要你決定的項目", data["blocking"]), ("不擋發佈、僅供參考", data["notes"])):
        if not rows:
            continue
        lines += [f"## {title}", ""]
        for n, row in enumerate(rows, 1):
            lines += [f"### {n}. {row['title']}", f"- 風險：{row['risk']}", f"- 試過什麼：{row['tried']}",
                      f"- 哪個功能用到它：{row['used_by']}", f"- 整個功能刪掉會少什麼：{row['if_removed']}", ""]
    if data["upgraded"]:
        lines += ["## 自動修掉的漏洞", "", "| 套件 | 原版本 | 新版本 | 風險 |", "|---|---|---|---|"]
        lines += [f"| {u['name']} | {', '.join(u['from'])} | {u['to']} | {SEVERITY[u['severity']]} |"
                  for u in data["upgraded"]]
    return "\n".join(lines) + "\n"


def run(candidate, results_dir, out, repo=None):
    meta = common.read_json(os.path.join(candidate, "meta.json"), {})
    replay = common.read_json(os.path.join(candidate, "replay.json"))
    plan = common.read_json(os.path.join(candidate, "plan.json"))
    missing = [] if replay else ["重播修補提交"]
    if not plan:
        missing.append("自動修漏洞")
    results = {}
    # Later rounds live in round2/ and win over the first round.
    for path in sorted(glob.glob(os.path.join(results_dir, "**", "verify-*.json"), recursive=True),
                       key=lambda p: ("round2" in p, p)):
        row = common.read_json(path)
        # Only a result for the final commit counts: round one is void once anything was demoted.
        if row.get("sha") == meta.get("sha"):
            results[row["leg"]] = row
    gate = common.read_json(os.path.join(results_dir, "gate.json"))
    if not gate or gate.get("sha") != meta.get("sha"):
        missing.append("最終安全掃描")
        gate = None
    flaky = set()
    for path in glob.glob(os.path.join(results_dir, "**", "verify-*.json"), recursive=True):
        flaky |= set(common.read_json(path).get("flaky", []))
    blocking, notes = unresolved(replay or {"commits": []}, plan, results, gate, missing)
    upgraded = [{k: op[k] for k in ("name", "from", "to", "severity", "ids")}
                for op in (plan or {}).get("ops", []) if op["chosen"] != "drop"]
    data = {"target": meta.get("target"), "source": meta.get("source"), "sha": meta.get("sha"),
            "passed": not blocking, "blocking": blocking, "notes": notes, "upgraded": upgraded,
            "replayed": sum(c["status"] == "applied" for c in (replay or {"commits": []})["commits"]),
            "flaky": sorted(flaky), "needs_local_push": False,
            "scan": (gate or {}).get("table")}
    os.makedirs(out, exist_ok=True)
    common.write_json(os.path.join(out, "report.json"), data)
    with open(os.path.join(out, "report.md"), "w") as fh:
        fh.write(markdown(data))
    for variable, text in (("GITHUB_STEP_SUMMARY", markdown(data)),
                           ("GITHUB_OUTPUT", f"passed={'true' if data['passed'] else 'false'}\n"
                                             f"sha={data['sha']}\ntarget={data['target']}\n")):
        if os.environ.get(variable):
            with open(os.environ[variable], "a") as fh:
                fh.write(text)
    return data


if __name__ == "__main__":
    print("passed" if run(*sys.argv[1:])["passed"] else "not passed")
