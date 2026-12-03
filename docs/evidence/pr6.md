# PR6 evidence: a run end to end

Branch `oma/pr6-run`, on PR5 (`071cb6b00`). Commit `85755d180`. Run 2026-12-04.

What a run now does, in order: read the issue and the task context with the task token, plan, prepare the issue's vault with the task token, then create or continue the session. A turn interrupted by an OMA restart gets one continuation message.

## Data and design choices

- **Where the vault ID lives: nowhere in Multica.** The issue's earlier session records it (`vault_ids`), and the run's journaled plan holds it until the session exists. The first run for an issue creates the vault; a follow-up reads `GET /v1/sessions/{prior}` and reuses its vault. No table, no journal growth, nothing to keep consistent with OMA. The cost: a follow-up whose prior session is gone starts a new vault, and a crash between vault create and the journal write leaves one unused vault.
- **The vault is per issue and agent**, not only per issue. Two agents on one issue have different sessions, so different vaults. A shared vault would let agent B's run replace the bearer agent A's session is using, and A's MCP calls would then carry B's task token.
- **Rotation happens at claim**, before the run is journaled. The token is never in the journal, so a replay after a crash cannot rotate again; it does not need to, because the vault already holds it. `PrepareVault` is idempotent: a vault that exists is kept, a credential that exists is updated, a vault that is gone or archived is replaced.
- **Two vault credentials**, `static_bearer`, one per MCP URL: `<MULTICA_PUBLIC_URL>/api/mcp` and the connection's git gateway URL when set. Without `MULTICA_PUBLIC_URL` the session gets no Multica tools and no vault, and the server logs a warning.
- **MCP servers left the fingerprint.** On a continued session the bridge compares the session's `agent.mcp_servers` with the plan and sends `POST /v1/sessions/{id}` with the difference. The same update carries a metadata patch: the session keeps `multica_task_id` and `multica_requester_id` of the task it was created for, and OMA's inference proxy and the git gateway resolve the task from them. Both are compared first, so a replay after a crash sends nothing twice.
- **Tool permission is not overridden** (deviation from the brief). OMA's default policy is `always_allow` (`DEFAULT_PERMISSION_POLICY`), a session `tools` override replaces the agent's own tools (`applyOverrides`), and an ACP agent accepts only one global policy: an `mcp_toolset` whose policy differs from `agent_toolset_20260401`'s default is rejected (`validateAcpToolPermissionInput`). So a `tools` override adds nothing and can remove bash. A `requires_action` stop now fails the task with the fix in its message.
- **Continuation.** `session.error` "Work run failed" with retry status `exhausted`, then `session.status_idle` with `retries_exhausted`, moves the run to `interrupted` and sets `resumed`. `resume` journals `continuing`, then sends `The previous turn was interrupted before it finished. Check the workspace state and continue the task.`. An unconfirmed send is never repeated: the run reads the session's history for that message and fails after the submission timeout. A second interruption, "Work finalization failed", or any other `retries_exhausted` fails the task.
- **Prompt** (`prompt.go`): the Multica tools replace the `multica` CLI (tool name is the command with underscores, positional arguments in `args`), no repository is checked out (find them with `project_resource_list`, clone with plain `git clone`), push only `multica/<issue identifier>-<slug>`, merge requests through the `git` MCP server when attached. The built-in skills are not carried over; the prompt points at the tools instead.
- **Metadata**: `multica_task_id`, `multica_workspace_id`, `multica_issue_id`, `multica_requester_id` (from `GET /api/task-context` with the task token), `multica_fingerprint`.

## Files

| File | Change |
|---|---|
| `omaruntime/vault.go` (new) | `PrepareVault`, `SessionVault` |
| `omaruntime/prompt.go` (new) | the prompt moved out of `plan.go`, with the environment notes |
| `omaruntime/bridge.go` | task context read, vault preparation at claim, `BridgeConfig.MulticaMCPURL` |
| `omaruntime/sessions.go` | MCP and metadata sync on a continued session, `resume` |
| `omaruntime/events.go`, `journal.go` | interruption detection, states `interrupted` and `continuing`, `requires_action` message |
| `omaruntime/plan.go` | MCP servers out of the fingerprint |
| `handler/oma_supervisor.go` | passes `<MULTICA_PUBLIC_URL>/api/mcp` to the bridge |

## Checks

```
$ cd server && go build ./... && go vet ./internal/omaruntime ./internal/handler ./internal/service ./cmd/server ./cmd/migrate ./internal/mcpserver \
    && go vet -tags omaintegration ./internal/omaruntime                      # exit 0
$ go test -race -count=1 ./internal/omaruntime/... ./internal/mcpserver/...
ok  	github.com/multica-ai/multica/server/internal/omaruntime	1.412s
ok  	github.com/multica-ai/multica/server/internal/mcpserver	1.020s
$ DATABASE_URL=…/multica_test go test -race -count=1 -run 'TestOMA|TestSupervisorLease|TestQoderIssueLifecycle|TestWorkspaceDeletionManifest' ./internal/handler/
ok  	github.com/multica-ai/multica/server/internal/handler	9.015s
$ DATABASE_URL=…/multica_test go test -count=1 -run 'TestOMA|TestMCP' ./cmd/server/
ok  	github.com/multica-ai/multica/server/cmd/server	1.811s
$ cd scripts/credscan && go run . -dir ../../server ./...
credscan: 0 findings (286 loaded packages)
$ GOFLAGS=-tags=omaintegration go run . -dir ../../server ./internal/omaruntime/...
credscan: 0 findings (3 loaded packages)
```

The first credscan run found four `CRED-NAME` findings (fields and variables named `token`). They are now `ticket`, as the fork names them.

I did not run the whole `internal/handler` package; only `oma_supervisor.go` changed there (one URL passed to the bridge, one new test). PR3's evidence ran the package whole.

New tests, all with `-race`:

| Test | Shows |
|---|---|
| `TestPrepareVaultCreatesOnceAndReplacesTheBearer` | one vault, one credential per URL; two more preparations with a new token leave the same vault and credentials, bearers replaced |
| `TestPrepareVaultReplacesAVaultThatIsGone` | a missing or archived vault is replaced |
| `TestPrepareVaultSettlesACredentialItDidNotSee` | OMA refuses a second credential for a URL; the run finds and replaces it |
| `TestBridgePreparesTheIssueVaultAndReusesItForAFollowUp` | task 1: one vault, `vault_ids` on the create, both URLs hold task 1's token, no `mat_` in the create body, metadata with requester. Task 2 (same issue): same session, same vault, one create, both bearers now task 2's token, the only session update is the task ID |
| `TestBridgeCrashAfterRotationSubmitsOnce` | claim rotates and journals, the bridge is dropped; the next bridge makes exactly one create, no send, no second rotation |
| `TestBridgeWithoutPublicURLAttachesNoVaultOrServers`, `TestBridgeRefusesATaskWhenOMARefusesTheVault` | no vault without MCP servers; a refused vault fails the task without a session and without the token in the error |
| `TestMCPServersAreOnTheCreateRequest` | `agent_with_overrides` with both URL servers, no `tools` |
| `TestContinuedSessionGetsChangedMCPServers` | no update when the servers match (any order); an update before the message when the Multica URL changed, the git server is missing or none were set |
| `TestContinuedSessionGetsTheFollowUpsTaskMetadata` | the patch holds the new task ID and requester, never the fingerprint; a requester that is gone is set to null |
| `TestFingerprint` (changed) | the fingerprint survives a changed Multica MCP URL and a removed git server |
| `TestInterruptedTurnIsContinuedOnceInTheSameSession` | one continuation, the original prompt never sent, one create |
| `TestSecondInterruptionFailsTheTask` | the failure is "Work run failed"; still one send |
| `TestOtherRetriesExhaustedTurnsFail` | "Work finalization failed", another error and a bare `retries_exhausted` are not continued |
| `TestContinuationIsNeverSentTwiceAcrossARestart` | an unconfirmed send, three restarts, still one send; the message shows in the history and the run finishes |
| `TestUnconfirmedContinuationTimesOut`, `TestRejectedContinuationFailsTheTask`, `TestRateLimitedContinuationWaitsThenSendsOnce` | the failure paths; a rate-limited send is retried once after a restart |
| `TestPromptDescribesTheEnvironment` | tool naming, clone, branch and merge request notes; no `mat_`; no tool names when no server is attached |
| `TestRequiresActionNamesItsFix` | the failure message |

Mutation check: with the bearer replacement removed from `PrepareVault`, `TestPrepareVaultCreatesOnceAndReplacesTheBearer`, `TestPrepareVaultSettlesACredentialItDidNotSee` and `TestBridgePreparesTheIssueVaultAndReusesItForAFollowUp` fail.

PR2's live test against the local OMA below also still passes (`TestLiveSessionLifecycle`, 16.8 s: issue run, follow-up on the same session, lost create, cancel).

## Live run, local OMA without kind

- OMA: `oma-spike/oma` at `92c0d27`, `main-node`, `SANDBOX_PROVIDER=litebox`, Pi harness, `127.0.0.1:28703`, its own `postgres:16-alpine` (`pr6-oma-db`, 28701), data under the scratchpad. A new user, API key, Sonnet 5.5 model card (`probe.ok: true`; key read with `jq --rawfile`, never printed), environment and Pi agent with `agent_toolset_20260401` and `always_allow`.
- Multica: this branch's server and CLI built into one directory, `127.0.0.1:28704`, Postgres `pgvector/pgvector:pg17` (`pr6-multica-pg`, 28702), `MULTICA_PUBLIC_URL=http://127.0.0.1:28704`.
- Git gateway stand-in: a 40-line MCP server on 28705 (Go SDK) with one tool, `merge_request_create`. It logs the first 12 hex digits of SHA-256 of the bearer it receives, never the bearer.
- The workspace connected through `PUT /api/workspaces/{ws}/open-managed-agents` (first without a git gateway, then with `git_gateway_url: http://127.0.0.1:28705/mcp`), a Multica agent bound with `runtime_config.oma_agent_id`.

**(a) Issue to review, comment through MCP.** The issue (PR6-1) asked the agent to add the comment `mcp-comment-1` with `issue_comment_add`, set the status to `in_review` with the status tool, and reply `finished`. It was created at 04:27:56:

```
04:28:00 in_progress
04:28:03 in_review                     (7 s from creation)
comments: [{"author_type":"agent","content":"mcp-comment-1"}]
```

The agent's task messages show the tool calls, and the activity log separates its own status change from the lifecycle's (the lifecycle's carries `source` and `task_id`):

```
1 tool_use  mcp__multica__issue_comment_add
3 tool_use  mcp__multica__issue_status
5 text      finished
status_changed | agent | {"to": "in_progress", "from": "todo", "source": "open_managed_agents", "task_id": "…"}
status_changed | agent | {"to": "in_review", "from": "in_progress"}
```

**(b) The vault.** OMA after the first run:

```
GET /v1/vaults                         → vlt_Gij_tItveaxoZPuKwrlFq  "Multica PR6-1"  metadata {multica_issue_id, multica_workspace_id}
GET /v1/vaults/vlt_Gij…/credentials    → vcrd_DZrz_…  static_bearer  http://127.0.0.1:28704/api/mcp
GET /v1/sessions/session_P29t…         → vault_ids ["vlt_Gij…"], agent.mcp_servers [multica]
```

After the git gateway was added to the connection and a comment was posted on the issue (below), the same session lists both servers and the vault holds two credentials (`…/api/mcp` and `http://127.0.0.1:28705/mcp`).

**(c) Follow-ups reuse the session and the vault; the bearer changes.** Three comments in a row on PR6-1 (`mcp-comment-2` through `mcp-comment-4`, each also calling the stand-in's `merge_request_create`). OMA's credential timestamps around the third:

```
before: …/api/mcp updated_at 2026-12-03T20:28:53.146Z   …:28705/mcp 20:28:53.154Z
after:  …/api/mcp updated_at 2026-12-03T20:29:26.048Z   …:28705/mcp 20:29:26.053Z
```

The bearer OMA attached, as the stand-in saw it, against the task's own token hash in Multica's `task_token` table (read while the run was live; the rows are deleted when the task ends):

| Run | stand-in digest | `task_token.token_hash[0:12]` of the running task |
|---|---|---|
| second comment | `5289c492a775` | not sampled |
| third comment | `b3c82a43cc18` | `b3c82a43cc18` |
| fourth comment (after a server restart onto the final code) | `f983600fd3cb` | `f983600fd3cb` |

After all four runs OMA held one session and one vault for PR6-1 (plus the second issue's own): `["session_DIU3…","session_P29t…"]`, `["vlt_Gij…","vlt_QEb…"]`. After the fourth run the session's metadata read `multica_task_id` = the fourth task's ID (`01a23d9d-913d-…`), with the original `multica_fingerprint` (`059a848e945e…`) and the requester ID.

**(d) No token in what OMA or the logs keep.** `grep -c mat_` over the OMA session list, both sessions and their events, the vault list and credential list: 0. Over the OMA logs, the Multica logs and the stand-in's log: 0 each.

**(e) Restart mid-turn on this Pi harness, not the case the continuation handles.** An issue asked for `sleep 40`; OMA was SIGTERMed 12 s in and restarted 10 s later. The bridge retried through the outage (`OMA API transport failed` warnings), and OMA's recovered turn ended `session.status_idle` with stop reason `requires_action`, not `retries_exhausted`. The task failed with `OMA stopped: requires_action (the OMA agent asks for confirmation before using a tool; set its permission policy to always_allow)`. That text blamed the wrong cause for a restart; the commit's final wording names both causes ("or OMA restarted during the call"). The `Work run failed` signal comes from the `acp-sandbox` path, which this local setup does not run.

Perf: assignment to `in_review` was 7 s for a two-tool-call issue on Pi/LiteBox, under the 30 s limit. It is not the plan's kind baseline (15 s with Claude Code in a pod) and says nothing about that path.

## Cleanup

Only processes this run started were stopped, by recorded pids: the Multica server, the git gateway stand-in, and OMA with its process group. Then the containers `pr6-oma-db` and `pr6-multica-pg` were removed, and ports 28701 to 28705 were checked free.

## Not verified

- The continuation on a real interrupted turn. It is covered by tests that replay OMA's recorded error and idle events (shapes from `work-finalization.ts`, `docs/evidence/run-log.md`), not by a live OMA restart with `acp-sandbox`; the lead's kind run does that.
- Claude Code in a sandbox pod, the sandbox service, the git gateway and LLM gateway. The MCP calls here came from OMA's host (Pi), as the task allowed.
- A real git gateway MCP. The stand-in only shows that its bearer is the current task's token.
- ACP agents with `always_ask`: such an agent stops at `requires_action` and the task fails with the message above. Not run.
- Prior-session vault lookup when the prior session was deleted in OMA: unit-tested (`SessionVault` answers empty), not run live.
- The `internal/handler` package as a whole and the other touched packages' full suites beyond the ones listed under Checks.
