# Open Managed Agents provider: implementation plan

Goal: Multica tasks run on Open Managed Agents through a new runtime provider, `open_managed_agents`, in the Multica fork on v0.11.0, with every Multica feature an agent has today and no credential in the sandbox. Design: `docs/oma-runtime.md`.

## What changes

The Multica server gains a provider that claims tasks for agents bound to it, runs each as an OMA session, and reports back. It also gains a task context API and a Multica MCP endpoint that replaces the `multica` CLI for agents. Nothing changes for existing providers (Qoder, daemons).

## Settled before planning

- **The bridge code ports to v0.11.0 by renames only.** Trial on a scratch worktree, 2026-12-04: the server part of `feat/claude-managed-agents` applied onto `security/v0.11.0` with two conflicts (`handler/daemon.go`, `handler/qoder_connection.go`), both the fork's credential-name renames (`token…` → `ticket…`). After four one-identifier fixes `go build ./...` passed; the package's tests failed to compile on the same kind of rename (`daemon.Task.AuthToken`). Measured.
- **Repositories are not mounted.** The agent clones with `git` through the git gateway, from a URL the user gave or one it finds with Multica MCP (`project resource` tools). The sandbox image's system git configuration rewrites each company Git host to the gateway (`insteadOf`), so ordinary URLs work. Decided by the operator, 2026-12-04.
- **MCP servers can change on a live session.** OMA's session update accepts `agent.mcp_servers` (`packages/managed-agents-api/src/contracts/sessions.ts`, update body). Read from code.

## Data shapes (first, everything else follows)

```go
// Per workspace, saved encrypted with the connection.
type Connection struct {
    BaseURL, APIKey, EnvironmentID string // OMA
    GitGatewayURL                  string // e.g. https://git-gw.internal
    MaxConcurrency                 int
}

// Per Multica agent, in runtime_config.
type AgentConfig struct{ OMAAgentID string }

// What one run needs from OMA, computed purely from the claimed task.
type SessionPlan struct {
    Agent       string            // OMA agent ID
    MCPServers  []MCPServer       // multica, git (URL servers only)
    VaultID     string            // the issue's vault; bearer = task token
    Attachments []FileResource    // Multica attachments → OMA files, /data/attachments/...
    Metadata    map[string]string // multica_task_id, workspace, issue, requester
    Prompt      string
    Fingerprint string            // decides session reuse; excludes the task token
}

// Journal entry per run, in cloud_agent_connection.journal_encrypted (existing table).
type Run struct {
    TaskID, SessionID, Cursor string
    State      RunState // planned → session_ready → submitted → finished | cancelling
    PendingUploads []Upload
}
```

`SessionPlan` is a pure function of the task, the connection and Multica's task context; the bridge's shell only executes it. Every step re-reads current state (session status, vault contents, recorded uploads) and applies the difference, so a crash anywhere replays safely.

## PRs, in landing order

All on the Multica fork, stacked on `feat/oma-runtime-v0.11.0` (base `security/v0.11.0`). Each PR is one change with its own evidence.

```
PR1 ─ PR2 ─ PR3 ─┬─ PR6 ─ PR7 ─ PR8 ─ PR10
                 │    ▲
PR4 ─────────────┤    │
PR5 ─────────────┴────┘
PR9 (UI) after PR3, review-gated
```

PR4 and PR5 are independent of PR1 to PR3 and of each other. PR6 needs PR3, PR4 and PR5.

External dependencies, owned by other sessions: OMA fork `6159358` (managed launch) and `179cc90` (inference header), plus the restart and EPIPE fixes for PR6's restart box; sandbox-service branch `resolve`.

### PR1. Managed-provider plumbing, without Claude

- [ ] Depends on: nothing.
- [ ] Files: `server/internal/handler/daemon.go`, `qoder_connection.go`, `server/internal/middleware/managed_daemon.go`, `daemon_auth.go`.
- [ ] Change: take from `feat/claude-managed-agents` only the provider-generic pieces (managed daemon IDs by provider, provider-parameterised credential check), renamed for the fork. No Claude provider, no Claude UI.
- [ ] Result: Qoder behaves as before; a second provider can register managed daemons.
- [ ] Unit: `go test ./internal/handler/... ./internal/middleware/...`; credscan clean.
- [ ] Live: local server, an existing Qoder connection still registers and claims (stub Qoder API from its tests' fixtures).
- [ ] Perf: n/a (no hot path).

### PR2. `omaruntime`: API client, plan, events, journal

- [ ] Depends on: PR1.
- [ ] Files: new `server/internal/omaruntime/` (from `claudemanagedruntime`: `http.go`, `events.go`, `state.go`, `claim.go`; new `plan.go`).
- [ ] Change: the types above; `BuildPlan` as a pure function; Managed Agents client with base URL per connection, in-cluster `http://` allowed; events, reattach after a lost create, interrupt-based cancel, cleanup queue. Dropped: repository resources, GitHub token files, `github.com`-only, one-repository limit.
- [ ] Result: the package runs a session against a fixture OMA.
- [ ] Unit: table tests for `BuildPlan` (issue, comment follow-up, attachments; follow-up keeps the fingerprint when only the token changes); client tests on fixtures recorded from the spike's OMA.
- [ ] Live: against a local OMA (fork `6159358`), create, submit, read to `end_turn`.
- [ ] Perf: n/a.

### PR3. Provider, connection, lease supervisor

- [ ] Depends on: PR2.
- [ ] Files: migration (connection fields; `oma_supervisor_lease`), `server/internal/handler/oma_connection.go`, `server/cmd/server/main.go`, `router.go`.
- [ ] Change: provider `open_managed_agents`; workspace connection CRUD; supervisor elected by a lease row (`owner_id`, `lease_until`), not an advisory lock; one bridge loop per enabled workspace; runtime ID stable when the base URL changes.
- [ ] Result: connecting a workspace registers one `open_managed_agents` runtime; issues assigned to an agent on it are claimed.
- [ ] Unit: lease takeover and renewal; two supervisors against one database, one leads.
- [ ] Live: two server processes on one Postgres behind PgBouncer in transaction mode; exactly one runs the bridge; kill it, the other takes over within the lease.
- [ ] Perf: n/a.

### PR4. Task context API

- [ ] Depends on: nothing.
- [ ] Files: `server/internal/handler/task_context.go`, `router.go`, a query.
- [ ] Change: `GET /api/task-context` with a task token → requester, issue, project, the project's repositories.
- [ ] Result: the git gateway and Multica MCP read a task's scope with the task token only.
- [ ] Unit: token of another workspace, expired or deleted token, project without repositories.
- [ ] Live: curl with a real task token from a claimed task.
- [ ] Perf: n/a.

### PR5. Multica MCP from the CLI

- [ ] Depends on: nothing.
- [ ] Files: new `server/internal/mcpserver/`, `router.go`, `go.mod` (`github.com/modelcontextprotocol/go-sdk`), a table for upload intents.
- [ ] Change: Streamable HTTP at `/api/mcp`, task-token auth; one tool per CLI command, generated from the cobra tree, `--output json`; excluded: `daemon`, `login`, `setup`, `config`, `update`, `auth`, `repo checkout`; attachment download returns small content inline; `attachment_upload(path, target)` records an intent.
- [ ] Result: an MCP client lists the tools and posts a comment with a task token.
- [ ] Unit: the generated tool list equals the CLI command list minus the exclusions (fails when the CLI grows a command the generator misses); authorization is the CLI's.
- [ ] Live: an MCP client (the Go SDK's) calls `issue_comment_add` and `issue_status_set` on a running server.
- [ ] Perf: n/a.

### PR6. A run end to end

- [ ] Depends on: PR3, PR4, PR5; OMA fork; sandbox service on kind.
- [ ] Files: `server/internal/omaruntime/bridge.go`, `vault.go`, `prompt.go`.
- [ ] Change: a turn that fails because OMA restarted (stop reason `retries_exhausted` with `session.error` message "Work run failed" and `retry_status` exhausted, as the OMA fork's (d) run on kind showed) is followed once, in the same session, by a continuation message ("the previous turn was interrupted; check the workspace and continue"), not a replay of the original prompt: the turn may have had effects, and OMA marks the outcome "do not automatically replay". A harness that exits early produces the same signal and gets the same single continuation (the session survives; the OMA fork makes the failure clean); per-issue vault with the task token as bearer for both MCP URLs, replaced at each run; MCP servers on the session; metadata; prompt telling the agent to find repositories through Multica MCP and clone with `git`, its branch names and tools.
- [ ] Result: assigning an issue runs Claude Code in a sandbox pod and moves the issue to `in_review` with the agent's comment.
- [ ] Unit: vault rotation is idempotent; a crash between vault update and submit replays to one submission.
- [ ] Live, on kind with sandbox-service and OMA fork: (a) issue → `in_review`, comment posted by the agent through Multica MCP; (b) follow-up comment reuses the session; (c) cancel stops the sandbox's processes; (d) `env` inside the agent's Bash shows no `mat_` token and no provider key; (e) the agent lists the project's repositories through Multica MCP, clones one by its ordinary GitLab URL, and the git gateway stand-in logs the sandbox pod's IP; a URL outside the project is refused; (f) the inference upstream received `x-oma-multica-task-id` (header-echo stand-in for the LLM gateway).
- [ ] Perf: time from assignment to `in_review` for a one-command issue. Baseline: 15 s, the unmodified bridge in stage 2. Fails above 30 s.

### PR7. Attachments through the bridge

- [x] Depends on: PR6.
- [x] Files: `server/internal/omaruntime/attachments.go`.
- [x] Change: Multica attachments → OMA Files → `/data/attachments/`; recorded upload intents → collected outputs → Multica attachments.
- [x] Result: an issue with an image is visible to the agent; a file the agent writes and records appears on its reply.
- [x] Unit: intents without a file, files without an intent, replay after a crash uploads once.
- [x] Live: issue with a PNG; agent describes it; agent produces a report file that lands on the comment.
- [x] Perf: n/a.
- Built (see `docs/evidence/pr7.md`): outputs are flat (no subdirectories), so `skill_import_path` takes a .zip or .skill archive, not a directory; a bridge restart between the end of a turn and the upload loses the task credential, and the intents are then settled as not uploaded and named in the reply.

### PR8. Chat and squad leader

- [ ] Depends on: PR6.
- [ ] Files: `server/internal/omaruntime/` (from `qoderruntime`'s chat and `leader.go`).
- [ ] Change: chat turns and squad leader turns, as the Qoder bridge does them.
- [ ] Result: chatting with the agent works; a squad led by it delegates.
- [ ] Unit: ported tests.
- [ ] Live: a two-turn chat; a squad leader turn that triggers a member.
- [ ] Perf: n/a.

### PR9. UI (review-gated)

- [ ] Depends on: PR3.
- [ ] Files: `packages/core/runtimes/`, `packages/views/runtimes/`, `packages/views/agents/` (from the Claude branch's pages, renamed).
- [ ] Change: connect Open Managed Agents on the Runtimes page; pick an OMA agent when creating a Multica agent.
- [ ] Result: an admin connects a workspace and binds an agent without the API.
- [ ] Unit: web tests for the connection form and agent picker.
- [ ] Live: in the local web app, connect, bind, assign an issue (screens captured).
- [ ] Perf: n/a.
- [ ] Waits for the operator's review before merge.

### PR10. Skills and overrides

- [ ] Depends on: PR6.
- [ ] Change: Multica custom skills synced to OMA skills; model and thinking overrides mapped to OMA agents; each unmappable setting refused with a clear message.
- [ ] Live: an agent with a custom skill uses it in a run.

## Evidence at the end

A report under `docs/evidence/` with, per PR: commands run and their output, the live scenarios with Multica and OMA screenshots or API reads, and the perf numbers against the baseline.

## Not proven by this plan

- The company git gateway and LLM gateway themselves. The live boxes use local stand-ins with the same contract (source-IP resolve, header read); the real gateways are verified in the company environment.
- Runs surviving an OMA restart, until the OMA fork's fix lands.
- Load beyond a few concurrent runs.
