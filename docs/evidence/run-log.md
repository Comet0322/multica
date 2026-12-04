# Run log: Open Managed Agents provider (overnight, 2026-12-04)

Exit condition:

1. Multica fork: PR1–PR10 of `docs/oma-runtime-plan.md` as a local branch stack; `make test` and the frontend checks green; credscan clean; security scan triaged; PR6's live scenarios green on kind; evidence per PR in this folder.
2. OMA fork (`Comet0322/open-managed-agents`): managed launch, inference header, fixes (d) restart, (e) EPIPE, (a) drain, (c) logging, (b) registry; tested, (d) and (e) run on kind; pushed.
3. sandbox-service: `resolve` scanned, reviewed, merged to main.

Owners: lead session (this log, Multica fork); "Agent sandbox runtime 設計與權限" (OMA fork, sandbox-service); "sandbox-manager-c6" (end-to-end harness, `scripts/oma-e2e/`).

Branches (Multica fork):

| PR | Branch | Worktree |
|---|---|---|
| base | `feat/oma-runtime-v0.11.0` | `../multica-oma-runtime` |
| 1–3 | `oma/pr1-plumbing`, `oma/pr2-omaruntime`, `oma/pr3-provider` | `../multica-oma-pr123` |
| 6 | `oma/pr6-run` | `../multica-oma-pr6` |
| 7 | `oma/pr7-attachments` | `../multica-oma-pr7` |
| 8 | `oma/pr8-chat` | `../multica-oma-pr8` |
| 9 | `oma/pr9-ui` | `../multica-oma-pr9` |
| 10 | `oma/pr10-skills` | `../multica-oma-pr10` |
| 4 | `oma/pr4-task-context` | `../multica-oma-pr4` |
| 5 | `oma/pr5-mcp` | `../multica-oma-pr5` |
| e2e | `oma/e2e-harness` | `../multica-oma-e2e` |

Migrations: PR3 685–686, PR5 687–688, PR7 689.

| Time | Step | Result | Predicate moved |
|---|---|---|---|
| 2026-12-04 | Plan committed; owners assigned; PR1, PR4, PR5 started | | |
| 2026-12-04 | OMA fork: (c) `93c3bcf`, (e) `92c0d27` done; (d) design call | Lead decided: land clean-fail-and-retry first (bridge resubmits once in the same session); then try runner survival behind `OPENMA_WORK_KEEP_RUNNERS_ON_STOP=1`, timeboxed | OMA fork 2/5 fixes |
| 2026-12-04 | Harness found the smart-HTTP git path has no task token | PR4 extended: service key + `task_id`, running tasks only; response shape fixed and sent to the harness | Design gap closed |
| 2026-12-04 | PR1 done: `7789b1396` (+ evidence), rebased on base | Registry of managed daemon prefixes; `oma-managed-` → `open_managed_agents`; 25 handler tests incl. Qoder, race over importers, credscan 0; new tests fail on old code. Live server check not run (covered in-process) | PR 1/10 |
| 2026-12-04 | PR2 started on `oma/pr2-omaruntime` | | |
| 2026-12-04 | OMA fork (d) baseline green on kind (`3df05d0`) | OMA SIGTERM mid-turn: new host reconnects via connectReadonly, publishes; turn ends `retries_exhausted` + `session.error` "Work run failed" (retry exhausted); the next message in the same session completes. Launcher PATH default removes the wrapper. Bridge signal for resubmit: that error + stop reason | OMA fork 3/5 (c, e, d-baseline) |
| 2026-12-04 | OMA fork (d)(2) run survival tried with a keep-runners flag on kind | Runner exits 3 s after OMA stops: Work inputs transport ECONNREFUSED is fatal in the harness runtime (finalization drain-turn). Flag dropped; survival out of scope, recorded as a known limit | Scope settled |
| 2026-12-04 | PR4 done: `3a6f640cc` (+ evidence), rebased (docs conflict resolved to base) | `GET /api/task-context`, task token or service key + task_id; live run with a real daemon claim; 15 refusal cases tested; credscan 0. Requester = accountable user; repositories = project's `github_repo` resources | PR 2/10 |
| 2026-12-04 | PR5 done: `b1f4eb93e`..`058fde33a`, rebased | `/api/mcp`, 188 tools from the CLI via subprocess per call; local-input flags never offered; upload intents table (687–688); live: Go SDK client listed tools, commented, set status, token 401 after task end; credscan 0 | PR 3/10 |
| 2026-12-04 | OMA fork (e) green on kind (`92c0d27`); kind released by its owner | Harness exits mid-turn: that turn fails ("agent process exited… exit code 3", no EPIPE), next turn runs on a fresh runner. Same failure signal as a restart, so the bridge sends one continuation message, never a replay | OMA fork 4/5 (c, e, d) |
| 2026-12-04 | PR2 done: `b8d614e82`..`1165fd8bc`, PR1+PR2 rebased on base | `omaruntime`: pure `BuildPlan`, client, events, journal (state machine), 85 race tests, mutation check, live vs local OMA (issue, follow-up same session, lost create reattached, cancel 0.3 s). Found and fixed: `Done` removed by pointer | PR 4/10 |
| 2026-12-04 | PR3 started on `oma/pr3-provider` | | |
| 2026-12-04 | OMA fork all fixes done: (a) `ea5c78f`, (b) `6779975`; stack on b51ca89 ends at `6779975` | (a) a never-dispatchable Work is stopped and the drain continues (26/26); (b) a `registry:` agent uses the image's harness when the inventory pins the same id@version (acp-runtime 179/180, the 1 known base failure). Scan, review, push next | OMA fork 5/5 fixes |
| 2026-12-04 | OMA fork stack pushed to Comet0322 (fast-forward, no force): managed launch `8c411d5`, header `63ec7b6`, fixes top `9409696` | Gitleaks 0, Semgrep 0 on changed files, credscan 0 production; independent review fixed: stale-URL Work skipped (not stopped) for rolling URL changes, failed sandbox reads as gone. sandbox-service `resolve` review fix `5416b23`, scan clean (6 LOW Trivy), waits on kind rerun | Exit 2 met (OMA fork) |
| 2026-12-04 | PR3 done: `dbb3f2b1d`, `5655eb7be` (+ evidence) | Bridge loop, connection API, lease supervisor (685/686). Live A: two servers via PgBouncer 1.26.1 transaction mode, one leads; kill -9 → takeover 13.1 s; mid-run kill → same run finished, no replay; SIGTERM handover 1.0 s. Live B: issue → in_review 8 s; base-URL change keeps runtime ID | PR 5/10 |
| 2026-12-04 | Stack PR1→PR5 on `oma/pr5-mcp` (PR4, PR5 rebased; migrate map conflict resolved; `make sqlc` no drift; build ok). PR6 and PR9 started on Sonnet (operator's call) | | |
| 2026-12-04 | Harness on kind, direct mode (`oma/e2e-harness` `75e428bf2`; OMA `677997517`, resolve `5239cac`) | PASS a (12 s, limit 30), b (session reuse), d (no `mat_`/provider/OMA key in agent env), e (gateway allows project repo from the sandbox pod IP, refuses other), f (task id header on every LLM request). FAIL c: interrupt accepted but session stays running, child survives | Blocker found |
| 2026-12-04 | Sent to OMA fork owner: interrupt regression (blocker); deleted/idle sessions keep their sandbox (capacity) | | |
| 2026-12-04 | PR6 done: `85755d180` (+ evidence) | Vault per issue and agent (two static bearers, rotated at claim, never journaled); MCP servers on the session; follow-ups patch session metadata to the new task; one continuation on an interrupted turn (unit-tested on recorded shapes; real check on kind). Live, Pi on LiteBox: issue → in_review 7 s with the agent's own MCP comment and status; 3 follow-ups on one session, bearer digest matched each running task; no `mat_` in any OMA/Multica/stand-in log | PR 6/10 |
| 2026-12-04 | PR7 and PR8 started in parallel (Sonnet) | | |
| 2026-12-04 05:50 | Usage limit hit at ~03:5x stopped PR7, PR8, PR9 agents mid-work; resumed at 05:50 from saved state | sandbox-service `resolve` merged to main (`5416b23`) | Exit 3 met (sandbox-service) |
| 2026-12-04 05:50 | Session "sandbox-manager-c6" no longer listed; harness at `oma/e2e-harness` `59f44ecdb` (scenario a checks the MCP comment). Lead takes over the kind runs | OMA fork: deleted session releases its sandbox (`1326795`, local); cancel regression in progress | |
| 2026-12-04 | PR8 done: `ac01462ca` (+ evidence) | Chat (one OMA session per chat, turn 2 recalled turn 1), squad leader (one delegation comment, member triggered in 8 s, evaluations recorded), quick-create; PR3's 422s lifted; leader writes journaled, never replayed; 133 handler tests, race, credscan 0 | PR 7/10 |
| 2026-12-04 | PR10 started on `oma/pr10-skills` (on PR8) | | |
| 2026-12-04 | PR9 done: `29ab2bf69`..`099e354e0` (review-gated, not merged into the stack yet) | Connect form, detail page, agent picker and tab, 8 locales, docs in 6 locales; members may list OMA agents (agent create is open to members), settings stay admin-only. typecheck/lint green; core 3442, web 413, desktop 1019 tests pass; 11 date-dependent failures also on base. Live: 24 screenshots of connect, errors, bind, pause/resume, disconnect, member view | PR 8/10 |
| 2026-12-04 | Cancel root cause (OMA, upstream b51ca89 behaviour, not a fork regression; stage-2 build fails the same way) | `user.interrupt` stops the Work → runner's input feed gets 401 → runner exits without ACP `session/cancel`, Claude's tool child survives, session stays running. Fix goes in the runner's stop path (cancel the ACP turn, finalize `interrupted`, no input drain); in progress on the OMA fork. Also `d306341`: gone sandbox reads as exited (stopped a 7000× kill loop) | Blocker understood |
| 2026-12-04 | PR7 done: `631bc8bcf` (+ evidence); lead re-ran `make sqlc` on it: no drift | In: issue/comment attachments → OMA Files → `/data/attachments/`, added to continued sessions. Out: recorded intents settled once (migration 689), files from session outputs uploaded with the task token. Live: agent read a PNG's size and colours; its `report.md` attached to the issue; a follow-up's new file read in the same session. Fixed: uploads now carry Content-Type | PR 9/10 |
| 2026-12-04 | Cancel: interrupt now reaches the runner (input feed's stop → synthetic `user.interrupt` → ACP cancel), proven on kind with debug logs. Still red: claude-agent-acp 0.94.0 does not end the prompt on cancel; Bash tools run in their own session, out of a group kill; image lacks `ps` | Lead approved a deterministic stop: learn the stop from the feed, ACP cancel + 3 s grace, kill the process tree via /proc, finalize `interrupted`; add procps to the image. ~2 h | |
| 2026-12-04 08:0x | All 10 PRs stacked on `oma/final` (PR8 on PR7 and PR10 on PR8 merged by hand: both features kept in `bridge.go`/`prompt.go`, duplicate `Client.send` removed; omaruntime 229 tests pass); base docs replayed on top; credscan 0 | First full test run overloaded the machine (scan + Go + vitest together): timeouts only. Reran sequentially | Exit 1 in verification |
| 2026-12-04 08:0x | OMA fork cancel green on kind (`2ceae49`, local) | Interrupt during `sleep 300`: sleep gone in 3 s, session idle in 10 s, next message works. Stop reason is `end_turn` (the public schema has no `interrupted`; the bridge already treats interrupt + end_turn as a stop). Tree kill via /proc in the @openma/common patch; images need procps | Blocker cleared |
| 2026-12-04 | OMA lifecycle on kind | Delete/archive now release the sandbox (`6d2c0b9`: 3–4 s). Idle `acp-sandbox` sessions hold runner, Work claim and pod indefinitely (resident runner by upstream design; the idle-pause timer never fires for Environment Work); 4 idle sessions fill the runtime | Lead approved: runner idle exit behind `OPENMA_WORK_IDLE_EXIT_MS`, suspend the sandbox when the Work ends with no input, resume on next input. Kind goes to the Multica e2e first |
| 2026-12-04 ~09:30 | Full Go suite: only `internal/handler` failed (7 claim tests, order-dependent). Cause: the shared fixture runtime goes stale after 150 s in a long package run; same 7 fail on `security/v0.11.0`. Fix `a64a01539` (fixture heartbeats). Handler green twice on fresh DBs | Go suite green |
| 2026-12-04 ~10:00 | Kind e2e through Multica (`cad0413b3`, evidence `docs/evidence/e2e-kind.md`): b, c (also on OMA `6207ea7`), d, e (real task context), f, g (skill, model override), h (PNG in, report out), i (chat) PASS. a FAIL: agent's own comment blocks the in_review transition (revision check); a/a1 42 s/38 s over the 30 s limit: Claude Code takes 25 s to connect to Multica MCP. File resources not mounted in the pod (no `/data`); agent fell back to the download tool | Three product bugs; fixes started: lifecycle and MCP connect (Multica agents), `/data` mount (OMA fork owner), plus cancel→idle and idle-exit proofs on kind |
| 2026-12-04 ~10:30 | Security-scan SOP on `oma/final` vs `security/v0.11.0` (report: scratchpad `final/security-scan.md`) | New from the branch: Semgrep 2 (exec in `mcpserver/runner.go` accepted; GCM rule on a fixture enum, false positive → added to the fork's accepted rules, skill `427b53dc4`); gosec 3, all accepted rules; credscan 2 test literals → fixed `755d61687`; OSV/Trivy/govulncheck/Gitleaks/ClamAV/YARA nothing new from the branch (2 OSV advisories are database drift on base versions) | Scan triaged; rerun after the two fix branches |
