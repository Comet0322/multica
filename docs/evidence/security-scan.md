# Security scan: oma/final vs security/v0.11.0

Scanned head: `oma/final` 8f7b38beb (descendant of cad0413b3; 64 commits over the base). Base: `security/v0.11.0` 738d38669.
Command (both): `~/.claude/skills/security-scan/scripts/scan.sh <worktree> --branch <branch> --base security/v0.11.0 --out <dir>`
(all tools, ClamAV and YARA included, history scan on a clone). Raw results: `$S/runs/new` and `$S/runs/base` (scratchpad `runs/`).
New findings = same-tool result at head minus result on base, matched by rule, file and code text (not by line). Accepted rules: `multica-fork/accepted-rules/multica.txt`.
Code not modified, nothing committed or pushed.

## Summary

| Tool | Base | Head | New from this branch |
|---|---|---|---|
| Semgrep | 333 | 335 | 2 (1 accepted rule, 1 false positive needing a rule entry) |
| gosec | 525 | 528 | 3 new, all on accepted rules (plus 7 G104 that only moved text; accepted G104) |
| credscan | clean | 2 test | 2 (test-only CRED-DEFAULT) |
| govulncheck | 1 reachable (GO-2026-6278) | same | 0 |
| OSV-Scanner | 39 | 41 | 0 from the branch; 2 advisories published after the base run (see below) |
| pnpm audit | 39 | 40 | 0 from the branch; same dompurify advisory |
| Trivy | 1 critical, 5 high, ... | identical set | 0 |
| Gitleaks, tree | clean | clean | 0 |
| Gitleaks, history | 46 | 46 | 0 (no hit in the 64 branch commits) |
| ClamAV | clean (3.6M signatures) | clean | 0 |
| YARA | clean | clean | 0 |

No real issue found that needs a code fix. New dependency `github.com/modelcontextprotocol/go-sdk v1.9.0` (and `google/jsonschema-go v0.4.3`, `segmentio/asm`, `segmentio/encoding`, `yosida95/uritemplate/v3`, `golang.org/x/oauth2`, `golang.org/x/time`): no OSV, Trivy or govulncheck finding on any of them. pnpm: only a `packages/core/package.json` export entry changed; lockfile and workspace files untouched.

## Semgrep (2 new)

1. ERROR `dangerous-exec-command`, `server/internal/mcpserver/runner.go:82` (`exec.CommandContext(ctx, r.CLIPath, argv...)`). Accepted: rule `semgrep:dangerous-exec-command` ("daemon launches agent CLIs by design"). Check done: the binary is the daemon's own `CLIPath` (set in `server.go:81-93`, not caller input); the command line is argv; the environment is a fixed allowlist (HOME/TMPDIR/PATH reset to the task dir), with a timeout and output cap. No shell involved.
2. ERROR `detected-google-gcm-service-account`, `server/internal/omaruntime/testdata/session_get.json:5`. False positive: the line is the `type` field set to the enum value for a service account, an OMA `execution_identity` enum value in a recorded API fixture, not a Google credential (no key or private key material in the file). This rule is not on the accepted list, so `new-rules.py` exits 1 with this single new rule. Options: add `semgrep:detected-google-gcm-service-account  # OMA execution_identity enum in recorded API fixture (omaruntime testdata)` to `accepted-rules/multica.txt`, or change the fixture value to something the rule does not match. I recommend the accepted-rules entry (fixture is a recorded response; editing would alter it). Nothing else is needed.

## gosec (3 new rule hits, all accepted)

- MEDIUM G204 `server/internal/mcpserver/runner.go:82`: accepted `gosec:G204` (same reasoning as Semgrep #1).
- MEDIUM G304 `server/internal/mcpserver/server.go:197` (`os.ReadFile(path)` after `os.Stat`, size-capped by `maxInlineAttachment`) and `server/cmd/migrate/main.go:1057` (migration file from the migrations directory): accepted `gosec:G304`.
- LOW G104 at `handler/daemon.go:2177, 2426, 6204`, `handler/issue.go:3095-3099`, `handler/qoder_catalog.go:65, 78`, `omaruntime/skills.go:341`: accepted `gosec:G104` (unchecked errors in cleanup paths). No rule outside the accepted list appears in gosec.

## credscan (2 new, test-only, CRED-DEFAULT)

- `packages/views/runtimes/components/oma-detail-page.test.tsx:227` `apiKey: "k-secret"` and `packages/core/runtimes/oma-schema.test.ts:28` `api_key: "must-not-surface"`. Fake values in unit-test input; the second is a redaction assertion. Not real secrets and not in production code (credscan: 0 production). The company scanner counts tests, so the SOP fix is to build them at runtime (for example `["k", "secret"].join("-")`, `"must-not" + "-surface"`); a real fix is cheap but optional. Note the TS field names are the OMA API contract (`api_key`, `apiKey`), so only the values change. Recommend fixing these two before handover if the company scanner is the bar; the base is clean on credscan, so these are regressions of this branch.

## Dependencies (OSV, pnpm audit, Trivy, govulncheck)

- OSV +2 and pnpm audit +1 (high) are drift, not the branch: cross-spawn@7.0.6 `GHSA-m6qr-m48x-3xhh` (Windows argument injection; fixed in 7.1.0) and dompurify@3.4.17 `GHSA-hrxw-jjj6-2g2j` (SAFE_FOR_TEMPLATES bypass; fixed in 3.5.0, path `packages/core > posthog-js > dompurify`). Both advisories were published on 2026-12-03/04, after the base scan ran, and both packages sit at the same version in the base lockfile (the lockfile is unchanged on this branch). Re-running the base would show them too. Handle with the usual stage 1 triage (overrides if a fixed version exists and passes the 7-day release-age rule: dompurify 3.5.0 and cross-spawn 7.1.0 are only days old, so likely deferred).
- govulncheck: GO-2026-6278 reachable, identical on base (stdlib or existing dependency; not new).
- Trivy: identical finding set to base (misconfig LOW 14, MEDIUM 16, vuln CRITICAL 1, HIGH 5, MEDIUM 10, LOW 1).

## Secrets

- Gitleaks tree: 0. Gitleaks history: 46 hits, identical set to base (1 non-test, `web-search.ts:20`, generic-api-key, in upstream history). The 64 commits in `security/v0.11.0..oma/final` add 0 hits.
- Semgrep `detected-*-token`/`private-key`: none new.

## Scan completeness

Semgrep reports syntax errors in a few files on both base and head (same engine limitation, count unchanged in the Semgrep error type list); no Timeout errors. ClamAV loaded 3,628,218 signatures.
Two more fix branches will land on top; rerun `scan.sh` at the final head and compare against `runs/base`.
