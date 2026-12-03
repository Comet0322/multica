# PR2 evidence: `omaruntime` package

Branch `oma/pr2-omaruntime`, commits `0f32c20a7`, `8dcd87f87` and `47e88f766`, on PR1 (`e4b96fd27`). Run 2026-12-04.

## What was built

The new package `server/internal/omaruntime` is not yet wired into the server.

| File | Holds |
|---|---|
| `plan.go` | `Connection`, `AgentConfig` (`{"oma_agent_id": ...}`), `TaskContext`, `SessionPlan`, the pure `BuildPlan`, the fingerprint and the prompt |
| `claim.go` | `ClaimedTask`, the claim fields the runtime reads |
| `client.go` | Managed Agents client per base URL, error classification, `CheckEnvironment` and `CheckAgent` by lookup |
| `journal.go` | `Journal`, `Run` and `RunState` (`planned`, `creating`, `session_ready`, `submitting`, `submitted`, `finished`) |
| `sessions.go` | `Sessions` with `Open`, `Start`, `Advance`, `Cancel`, `Done` and `Cleanup`, plus the cleanup queue and `CancelSession` |
| `events.go` | Event polling with a page cursor and dedup, mapped to Multica task messages |
| `live_test.go` | Build tag `omaintegration`, which runs the package against a real OMA and records `testdata/` |

These parts were ported from `origin/feat/claude-managed-agents` (`server/internal/claudemanagedruntime`):

- event polling with a page cursor, the restart scan and the stop reasons
- `session.error`
- create with the prompt as the initial event
- reattach after a lost create, with one retry
- an unconfirmed prompt is never resent
- the follow-up continuation rules
- cancel by interrupt with the cleanup queue and the unresolved-create queue
- the load and save journal callbacks

These parts were dropped:

- GitHub token files and repository resources
- the `github.com` checks and the one-repository limit
- the vault, `agent_` and `env_` prefix checks
- the `anthropic-*` headers and the workspace-key logic
- the http refusal for non-loopback hosts
- the on-disk journal and its file lock
- the journal's binding hash and runtime ID, which belong to the PR3 bridge

## Unit tests, build, vet and credscan

```
$ (cd server && go build ./...)                                              # exit 0
$ (cd server && go vet ./internal/omaruntime && go vet -tags omaintegration ./internal/omaruntime)   # exit 0
$ (cd server && go test -race -count=1 ./internal/omaruntime)
Go test: 85 passed in 1 packages          # 46 top-level tests plus subtests

$ (cd scripts/credscan && go run . -dir ../../server ./...)
credscan: 0 findings (283 loaded packages)
$ (cd scripts/credscan && GOFLAGS=-tags=omaintegration go run . -dir ../../server ./internal/omaruntime/...)
credscan: 0 findings (3 loaded packages)
```

Each commit was checked alone in a temporary worktree with `go vet` (with and without the tag) and `go test`, and each passed.

The `BuildPlan` tables cover an issue run, a comment follow-up, a chat-less issue without comments or project, and listed attachments with unique, sanitized mount paths. `TestFingerprint` checks that the fingerprint stays the same for a follow-up with a new task and token, for new attachments, and for a rotated OMA key. It also checks that the fingerprint changes for another OMA agent, vault or environment, and when the git MCP server is removed.

A mutation check confirmed that the tests catch broken behavior. Each edit below was made alone, and the files were restored afterwards:

| Edit | Tests that failed |
|---|---|
| Report events before the run's prompt | `TestRecordedIssueRunThenFollowUp`, `TestFollowUpContinuesIdleSession`, `TestUnconfirmedSubmissionIsNeverResent` |
| Put the task ID in the fingerprint | `TestFingerprint`, `TestFollowUpContinuesIdleSession`, `TestRecordedIssueRunThenFollowUp`, `TestRejectedFollowUpStartsNewSession` |
| Allow unlimited create retries | `TestAmbiguousCreationRetriesOnceWhenNotListed`, `TestAmbiguousCreationFailsAfterOneRetry` |
| Do not fall back after a rejected follow-up send | `TestRejectedFollowUpStartsNewSession` |

## Live run against a local OMA

The OMA spike checkout `oma-spike/oma` was used unchanged. It is at fork commit `92c0d27`, five commits past `6159358`, and has the fork's restart, EPIPE and inference-header fixes. It ran as `main-node` on `127.0.0.1:28411` with `SANDBOX_PROVIDER=litebox` and its own `postgres:16-alpine` on `127.0.0.1:28412`. Its data directory and env file were in the session scratchpad. A new user, API key, Sonnet 5.5 model card (`probe.ok: true`), environment and Pi agent (the default harness) were created for the run, as `docs/oma-runtime.md` "Spike" describes. The model key was read from its file by `jq --rawfile` and was never printed.

```
$ OMA_LIVE_BASE_URL=http://127.0.0.1:28411/v1 OMA_LIVE_KEY_FILE=<scratchpad>/oma-key \
  OMA_LIVE_ENVIRONMENT_ID=env_oLklz7NcsNm61FGOJQKCG OMA_LIVE_AGENT_ID=agent__3EARDp1ZYetuBmnOr4X2 \
  go test -tags omaintegration -run TestLive -count=1 -v ./internal/omaruntime      # at 47e88f766
=== RUN   TestLiveSessionLifecycle
    1. issue run: create from the plan, read events to end_turn
      message 1 text  pong
      session session_3tn66vBmcJLRvoj33u9IF state finished completed true output "pong" after 3.19s
    2. comment follow-up: new task token, same fingerprint, the prior session continues
      message 1 tool_use bash
      message 2 tool_result  follow-up-ok
      message 3 text  done
      session session_3tn66vBmcJLRvoj33u9IF continued true completed true output "done" after 2.072s
    3. lost create: the session made before the answer was lost is reattached, not recreated
      message 1 text  pong
      created session_8KRm4F2rfNwzPiOM-3ZUa, reattached session_8KRm4F2rfNwzPiOM-3ZUa, completed true
    4. cancel: a run in a long bash command is interrupted and dropped
      message 1 tool_use bash
      session session_zeyNPJP9iQvSBf0KVs892 status idle after 299ms; runs 0, cleanup 0, unresolved 0
--- PASS: TestLiveSessionLifecycle (13.69s)
```

The test reopens `Sessions` from the journal before every `Advance`, so each live step also crosses a restart. The fixtures in `testdata/` come from an earlier run of the same test with `OMA_LIVE_RECORD=1`. Before writing, the test checks that the fixtures contain neither the API key, `mat_` nor `sk-ant`.

The first live run found a bug. `Done` removed a run by pointer, so a `Run` read before a restart was never dropped, and the follow-up then saw its prior session as used by another run. `Done` now removes by task ID, and `TestDoneDropsTheRunAfterARestart` covers this.

These facts come from OMA itself, read with curl and the live test:

- A session created with `initial_events` does not list that user message in its history. A prompt sent later does appear in the history, with `processed_at`.
- An interrupt makes the session idle in about 0.3 s, and the interrupted turn ends with stop reason `end_turn`. The LiteBox `sleep` process was gone afterwards.
- OMA accepts `agent: {"type": "agent_with_overrides", "id", "mcp_servers": [{"type": "url", ...}]}` together with `vault_ids` on create (HTTP 201).
- `GET /v1/sessions?agent_id=...&created_at[gte]=<RFC 3339>&order=desc` lists sessions with their metadata, and the reattach depends on this list.
- An agent ID can contain a double underscore (`agent__3EAR...`), so a prefix pattern is the wrong check. Lookup is the right one.

## Cleanup

```
$ kill <main-node pid> <pnpm pid>; docker rm -f pr2-oma-pg
$ ss -ltn | grep -E ':2841[0-9]'          # none
```

During the run, something outside this session sent SIGTERM to this OMA at 03:41:03. Another agent's e2e OMA (`oma-e2e-state`) was running on the same machine at that time. OMA was restarted on the same database before the final live run, and the other OMA was left running.

## Not verified

- MCP servers and the vault on a live run. The create body with both was accepted, but no session used them. Attaching them, and the `mcp_toolset` tools they may need, are PR6 work.
- Attachments on a real session. `BuildPlan` plans them and the create body carries them, but no OMA file was uploaded (PR7).
- The in-sandbox `acp-sandbox` harness. Only Pi ran, because kind was not available here.
- A continued session gets no new attachments, because the attachments are outside the fingerprint. PR7 must add them to the live session.
