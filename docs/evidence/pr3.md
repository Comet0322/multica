# PR3 evidence: provider, connection, lease supervisor

Branch `oma/pr3-provider`, on PR2 (`1165fd8bc`). Run 2026-12-04.

| Commit | Holds |
|---|---|
| `dbb3f2b1d` feat(omaruntime): bridge Multica's daemon protocol to OMA sessions | `omaruntime/bridge.go`, `Sessions.Refuse`, `Client.ListAgents`, a client that names its service in errors |
| `5655eb7be` feat(runtimes): Open Managed Agents provider with a lease-elected supervisor | migrations 685/686, `handler/oma_connection.go`, `oma_supervisor.go`, `oma_disconnect.go`, `cloud_agents.go`, routes, the provider-generic guards |

## Connection API

All routes are under `/api/workspaces/{id}` and need a workspace owner or admin, reads included. They sit beside Qoder's `/qoder` routes. A member gets 403 on every one (`TestOMAConnectionRoutesRefuseMembers`). Requests carry `Authorization: Bearer <JWT or PAT>` and `X-Workspace-ID`.

| Method and path | Body | Answer |
|---|---|---|
| `GET /open-managed-agents` | none | the view |
| `PUT /open-managed-agents` | settings | the view; 400 when OMA refuses the environment lookup; 409 while tasks run or the journal holds sessions |
| `POST /open-managed-agents/check` | settings | `{"ok":true}`, or 400 with the reason; saves nothing |
| `GET /open-managed-agents/agents` | none | `{"items":[{"id":"agent_…","name":"pi-pr3"}]}`, read with the saved key; 409 before a connection exists |
| `POST /open-managed-agents/stop` | none | the view with `enabled:false`, `status:"stopped"`; the bridge credential is revoked; 409 while tasks run |
| `POST /open-managed-agents/resume` | none | the view with `enabled:true`, `status:"starting"`; a new bridge credential |
| `DELETE /open-managed-agents` | `{"expected_active_agent_ids":["<agent uuid>", …]}` | the empty view; the runtime is deleted and its agents unbound. 409 `runtime_delete_plan_changed` with the current agents when the list differs; 404 when not connected |

Settings (`PUT` and `check`). Unknown fields are refused with 400.

```json
{
  "name": "OMA local",
  "base_url": "http://127.0.0.1:28422/v1",
  "api_key": "<OMA API key; empty keeps the saved one>",
  "environment_id": "env_…",
  "git_gateway_url": "https://git-gw.internal/mcp",
  "max_concurrency": 2
}
```

`name` defaults to "Open Managed Agents", `max_concurrency` to 3 (1 to 10), `git_gateway_url` to none. `base_url` takes `http` or `https`, with no credentials, query or fragment. A new connection starts enabled. Saving a stopped connection leaves it stopped.

View:

```json
{
  "configured": true, "available": true,
  "name": "OMA local", "base_url": "http://127.0.0.1:28422/v1",
  "environment_id": "env_WHfPYSBw3QGcHabVMh30m", "git_gateway_url": "",
  "has_api_key": true, "max_concurrency": 2,
  "enabled": true, "status": "online", "last_error": "",
  "runtime_id": "eb1f4d3a-4365-4ec2-aaee-4519decddd04",
  "active_runs": 0, "queued_runs": 0
}
```

`status` is `starting`, `online`, `offline` (online but no heartbeat in 45 s), `error` or `stopped`. `available` is false without `MULTICA_VCS_SECRET_KEY`. `runtime_id` is empty until the bridge registers.

Binding a Multica agent: `POST /api/agents` (or `PUT /api/agents/{id}`) with `runtime_id` set to the view's `runtime_id` and `runtime_config: {"oma_agent_id": "agent_…"}`. The server looks the agent up in OMA with the saved key. An unknown agent gives 400 `validate OMA agent: OMA API returned HTTP 404`. Skills, custom env, custom args, MCP config, model, thinking level and service tier are refused with 400, as for Qoder.

For the e2e harness (`scripts/oma-e2e/up.sh`):

```sh
OMA_E2E_CONNECT_ROUTE='PUT /api/workspaces/{ws}/open-managed-agents'
OMA_E2E_CONNECT_BODY='{"base_url":"{base_url}","api_key":"{api_key}","environment_id":"{environment_id}"}'
```

## Design

- **Runtime.** Each connection's bridge registers the managed daemon `oma-managed-<workspace id>` with provider `open_managed_agents` and `runtime_mode` `cloud`, under the connection's daemon token (`mdt_`, one hour, renewed by the supervisor). The daemon ID does not depend on the settings, so the runtime keeps its ID when the base URL changes.
- **Bridge** (`omaruntime.Bridge`). One loop per connection, every 3 s: stop sessions queued for cleanup, heartbeat, then a step bounded to 30 s. A step follows each run's Multica task status, starts dispatched tasks, advances the run through PR2's `Sessions`, reports messages, pins the session ID, and completes or fails the task. Then it claims while runs are fewer than `max_concurrency`. The bridge reads the issue with the task's own token. A task it cannot plan is recorded as a failed run and reported like any other. PR3 passes no vault and no Multica MCP URL; PR6 adds both.
- **Lease.** `cloud_agent_supervisor_lease(provider, owner_id, lease_until)` holds one row per provider, with a unique index on `provider` (migration 686). Every server runs `RunOMAConnections`, which tries the lease every 3 s with one statement:

  ```sql
  INSERT INTO cloud_agent_supervisor_lease AS l (provider, owner_id, lease_until)
  VALUES ($1, $2, now() + make_interval(secs => 15))
  ON CONFLICT (provider) DO UPDATE SET owner_id = excluded.owner_id, lease_until = excluded.lease_until
  WHERE l.owner_id = excluded.owner_id OR l.lease_until < now()
  RETURNING owner_id
  ```

  A row back means this server leads. The time is the database's, and the statement keeps no session state, so it works in any PgBouncer pool mode. The leader runs one bridge per enabled connection whose owner is still an admin. A renewal that fails or takes longer than 3 s stops all its bridges at once, 12 s before the lease can expire. A graceful shutdown sets `lease_until = now()`, so the next server takes over on its next try. The owner ID is `host/pid/random`.
- **Fencing.** The journal write is `UPDATE cloud_agent_connection … WHERE revision = <bridge's revision> AND enabled AND EXISTS (lease held by this owner, unexpired)`. When no row matches, the write fails. `Sessions` then returns a `PersistenceError` and the bridge stops. Save, stop, resume and workspace deletion all raise the revision. So neither a stale leader nor a bridge started for older settings can overwrite the journal. This replaces Qoder's `busy_until` step lock. Cost: a save that races a claim can leave that one task dispatched; the runtime sweeper fails it after 5 minutes.
- **Guards carried from the Claude branch**, made provider-generic:
  - Agent config validation by provider (`validateCloudAgentConfig`).
  - Override refusal (`qoderOverrides.validate(provider)`).
  - The connection-owned runtime refuses generic delete, unbind-delete and access revocation (`connectionManagesRuntime` and `refuseManagedRuntime`). For OMA this applies only to the `oma-managed-` daemon's runtime.
  - Workspace deletion stops the connection, stops its sessions and deletes the row (`prepareOMAWorkspaceDeletion`).
  - The issue lifecycle moves `todo`/`backlog` to `in_progress` on start and to `in_review` on success. `LockQoderTaskIssue` now takes both providers and returns the provider, which the activity's `source` records.
  - Chat answers 422 "Open Managed Agents does not support chat yet; assign an issue to this agent instead". Quick-create answers 422 `agent_unavailable`.

## Unit and integration tests

Postgres for the tests: a throwaway `pgvector/pgvector:pg17` container `pr3-oma-pg` on `127.0.0.1:28421`, database `multica_test`, migrated with `go run ./cmd/migrate up` (to `686_cloud_agent_supervisor_lease_provider_index`).

```
$ (cd server && go build ./... && go vet ./internal/omaruntime ./internal/handler ./internal/service ./cmd/server ./cmd/migrate \
    && go vet -tags omaintegration ./internal/omaruntime)            # exit 0
$ (cd scripts/credscan && go run . -dir ../../server ./...)
credscan: 0 findings (283 loaded packages)
$ (cd scripts/credscan && GOFLAGS=-tags=omaintegration go run . -dir ../../server ./internal/omaruntime/...)
credscan: 0 findings (3 loaded packages)
```

The new tests:

```
$ go test -race -count=1 -v -run 'TestSupervisorLease|TestOMAJournal' ./internal/handler/
--- PASS: TestSupervisorLeaseAcquireRenewAndTakeover (0.03s)
INFO supervisor lease acquired; running bridges provider=test-lease-01a23d7f-… owner_id=server-b
WARN supervisor lease lost; stopping bridges … owner_id=server-b error="database unreachable"
INFO supervisor lease acquired; running bridges provider=test-lease-01a23d7f-… owner_id=server-a
    oma_supervisor_test.go:179: stale leader stopped 133.470442ms after the cut; server-a took over 787.660044ms later
INFO supervisor lease acquired; running bridges … owner_id=server-b
--- PASS: TestSupervisorLeaseOneOfTwoServersLeads (6.46s)
--- PASS: TestOMAJournalWritesAreFencedByRevisionAndLease (0.02s)

$ go test -count=1 -v -run 'TestOMA' ./internal/handler/
--- PASS: TestOMAConnectionLifecycle (0.11s)
--- PASS: TestOMARuntimeKeepsItsIDWhenTheBaseURLChanges (0.03s)
--- PASS: TestOMAAgentBindingIsValidatedWithOMA (0.05s)
--- PASS: TestOMARefusesQuickCreate (0.00s)

$ go test -count=1 -v -run 'TestOMAConnectionRoutesRefuseMembers' ./cmd/server/
--- PASS: TestOMAConnectionRoutesRefuseMembers (0.01s)

$ go test -race -count=1 -run TestBridge -v ./internal/omaruntime
--- PASS: TestBridgeRunsAnIssueTaskToCompletion
--- PASS: TestBridgeFailsATaskWithoutAnOMAAgent
--- PASS: TestBridgeStopsTheSessionOfACancelledTask
```

| Test | Shows |
|---|---|
| `TestSupervisorLeaseAcquireRenewAndTakeover` | the first server wins and the second loses; the holder renews; an expired lease is taken over; the former holder cannot renew; a released lease is free |
| `TestSupervisorLeaseOneOfTwoServersLeads` | two `lead` loops on one database (TTL 900 ms, renewal 150 ms): one leads; when its database is cut it stops within one renewal, and the other takes over only after expiry; the stale server does not lead again on reconnect; a graceful stop hands over at once; never two leaders at once |
| `TestOMAJournalWritesAreFencedByRevisionAndLease` | journal writes from another owner, an older revision, or after the lease expired are refused |
| `TestOMAConnectionLifecycle` | save, key never in the view or in plaintext in the row, blank key kept, bad environment / unknown field / bad URL refused, check, agent list, stop revokes the credential, save keeps a stopped connection stopped, resume, 409 while a task runs, generic runtime delete refused, disconnect with plan confirmation |
| `TestOMARuntimeKeepsItsIDWhenTheBaseURLChanges` | 127.0.0.1 then localhost: the old credential is refused, the new one registers the same runtime, the agent stays bound |
| `TestOMAAgentBindingIsValidatedWithOMA` | create/update refused without a connection, without a binding, with an unknown OMA agent, or with a model override; accepted with a known agent |
| `TestQoderIssueLifecycle/oma_success` | an OMA task moves its issue `todo` → `in_progress` → `in_review`, with two activities whose `source` is `open_managed_agents` |
| `TestBridge*` (omaruntime) | against a fake Multica and a fake OMA: a claimed issue task runs to `complete` with its output, started and pinned once; a task without an OMA agent fails without a session; a cancelled task's session is interrupted and the cancel acknowledged |

Touched packages with the race detector:

```
$ DATABASE_URL=…/multica_test go test -race -count=1 ./internal/omaruntime/... ./internal/handler/... ./internal/middleware/... \
    ./internal/service/... ./cmd/server/... ./cmd/migrate/... ./internal/migrations/...
ok  	github.com/multica-ai/multica/server/internal/omaruntime	1.274s
ok  	github.com/multica-ai/multica/server/internal/handler	232.857s
ok  	github.com/multica-ai/multica/server/internal/middleware	1.487s
ok  	github.com/multica-ai/multica/server/internal/service	69.521s
ok  	github.com/multica-ai/multica/server/cmd/server	20.076s
FAIL	github.com/multica-ai/multica/server/cmd/migrate	27.974s   # "FATAL: sorry, too many clients already" (container max_connections 100)
ok  	github.com/multica-ai/multica/server/internal/migrations	2.054s

$ DATABASE_URL=…/multica_test go test -race -count=1 ./cmd/migrate/
ok      github.com/multica-ai/multica/server/cmd/migrate   (82 passed)
```

The three `cmd/migrate` failures in that run were connection refusals from the throwaway Postgres (100 connections) while seven packages shared it. The package passed alone. The previous full run passed `cmd/migrate` as well.

The first full run found `TestWorkspaceDeletionManifestCoversPublicSchema` failing on the new table. The table is now classified `keep` (one row per provider, not workspace-owned). The same run also failed `cmd/server` `TestNotification_CurrentMembership/issue_reaction/delete` with a 500 on member delete. That test passed alone, and the whole `cmd/server` package then passed alone with `-race` (875 tests). It is a flake under the shared-database load, unrelated to this change.

## Live A: two servers through PgBouncer in transaction mode

- Postgres: `pr3-oma-pg` on 28421, database `multica_live`.
- PgBouncer: `edoburu/pgbouncer` 1.26.1 on 28420, with `pool_mode = transaction` (read back from the container's `pgbouncer.ini`). The image's default prepared-statement setting was kept, and the server needed no `DATABASE_URL` option.
- Servers: two processes of the same binary from `5655eb7be`, ports 28424 (A) and 28425 (B), both with `DATABASE_URL=postgres://…@127.0.0.1:28420/multica_live`. They share `JWT_SECRET` and `MULTICA_VCS_SECRET_KEY` from a 0600 env file in the scratchpad.

Exactly one leads. After connecting the workspace (below), A runs the bridge, and B's log has no supervisor or bridge line:

```
server-a 04:04:53.183 INF supervisor lease acquired; running bridges provider=open_managed_agents owner_id=Oort/394287/ac08a80375b9
server-a 04:05:13.224 INF OMA bridge started workspace_id=413a10c0-… revision=1 owner_id=Oort/394287/ac08a80375b9
server-a 04:05:13.235 INF OMA runtime registered workspace_id=413a10c0-… runtime_id=eb1f4d3a-4365-4ec2-aaee-4519decddd04
```

Kill the leader (`kill -9`, its recorded pid):

```
kill -9 server-a 394287 at 04:06:22.226
server-b 04:06:35.317 INF supervisor lease acquired; running bridges provider=open_managed_agents owner_id=Oort/394296/b17e31a0d22c
server-b 04:06:35.321 INF OMA bridge started workspace_id=413a10c0-… revision=2 owner_id=Oort/394296/b17e31a0d22c
server-b 04:06:35.329 INF OMA runtime registered … runtime_id=eb1f4d3a-4365-4ec2-aaee-4519decddd04
lease row: open_managed_agents|Oort/394296/b17e31a0d22c|t
```

Takeover came 13.1 s after the kill. The bound is the 15 s lease plus at most one 3 s retry. The next issue ran on B (`pong-from-server-b`, `todo` → `in_review` in 9 s). A restarted as a follower and logged no lease line.

A run in flight across a failover. The issue asked for `sleep 25; echo survived-failover`. B was killed 4 s into the run. A took over 16.4 s later, resumed the journal, and finished the same run:

```
kill -9 server-b 394296 at 04:07:12.751
server-a 04:07:29.154 INF supervisor lease acquired; running bridges … owner_id=Oort/399338/5209bc7c24d1
server-a 04:07:29.165 INF OMA bridge started … revision=2
04:07:43 in_review    comments: [{"author_type":"agent","content":"survived-failover"}]
```

The task's messages show no replay: `1 tool_use`, `2 tool_result survived-failover`, `3 text survived-failover` (`task_message`, ordered by `seq`).

Graceful shutdown (`kill -TERM` A while B runs): A released the lease, and B took over 1.0 s later.

```
SIGTERM server-a 399338 at 04:09:45.143
server-b 04:09:46.147 INF supervisor lease acquired; running bridges … owner_id=Oort/407131/9ee957956393
```

## Live B: a local OMA through the connection API

- OMA: the spike checkout `oma-spike/oma`, unchanged, at fork commit `92c0d27`. It ran `main-node` with `SANDBOX_PROVIDER=litebox` on 127.0.0.1:28422.
- OMA storage: its own `postgres:16-alpine` (`pr3-oma-db`) on 28423, with data directories in the scratchpad.
- OMA setup: a new user, an API key, a Sonnet 5.5 model card (`"probe":{"ok":true}`), an environment, and a Pi agent `agent_K177fXoDs0r3vupoKJoYP`.
- Keys: the model key went from `~/.config/multica-sandbox/anthropic-key` straight into `jq --rawfile`. The OMA key stayed in a 0600 file. Neither was printed.

Connect, list, bind (server B's API, A leading):

```
POST /api/workspaces/$WS/open-managed-agents/check   → {"ok":true}  HTTP 200
PUT  /api/workspaces/$WS/open-managed-agents         → {"configured":true,…,"base_url":"http://127.0.0.1:28422/v1",…,"status":"starting","runtime_id":""}  HTTP 200
GET  /api/workspaces/$WS/open-managed-agents/agents  → {"items":[{"id":"agent_K177fXoDs0r3vupoKJoYP","name":"pi-pr3"}]}
GET  /api/workspaces/$WS/open-managed-agents         → {…,"status":"online","runtime_id":"eb1f4d3a-4365-4ec2-aaee-4519decddd04"}
POST /api/agents {runtime_config:{oma_agent_id:"agent_doesnotexist"}} → {"error":"validate OMA agent: OMA API returned HTTP 404"}  HTTP 400
POST /api/agents {runtime_config:{oma_agent_id:"agent_K177…"}}       → HTTP 201, agent edefbfe7-…
```

Issue to review. `POST /api/issues` with `status: todo` and the agent as assignee. The description was "Run `echo pong-from-oma` with your bash tool and reply with its output only."

```
04:05:38 in_progress
04:05:41 in_review
comments: [{"author_type":"agent","content":"pong-from-oma"}]
```

Base URL change. `PUT` again with `base_url: http://localhost:28422/v1` and `api_key: ""`:

```
{"base_url":"http://localhost:28422/v1","status":"online","runtime_id":"eb1f4d3a-4365-4ec2-aaee-4519decddd04"}
runtimes with provider open_managed_agents: [{"id":"eb1f4d3a-…","daemon_id":"oma-managed-413a10c0-…","status":"online"}]
agent edefbfe7-…: runtime_id eb1f4d3a-…
server-a 04:05:48.264 INF OMA bridge stopped … revision=1
server-a 04:05:48.268 INF OMA bridge started … revision=2
server-a 04:05:48.276 INF OMA runtime registered … runtime_id=eb1f4d3a-4365-4ec2-aaee-4519decddd04
```

The next issue ran on the same runtime (`pong-after-base-url-change`, `in_review` 9 s after creation). Both tasks are `completed` on runtime `eb1f4d3a-…`, each with its own OMA session.

Refusals and lifecycle routes, live:

```
POST /api/chat/sessions/{id}/messages        → 422 {"error":"Open Managed Agents does not support chat yet; assign an issue to this agent instead"}
POST /api/issues/quick-create                → 422 {"code":"agent_unavailable","reason":"Open Managed Agents runs existing issues only; …"}
POST …/open-managed-agents/stop              → {"enabled":false,"status":"stopped",…}
DELETE /api/runtimes/eb1f4d3a-…              → 409 {"code":"runtime_managed_by_connection","error":"disconnect Open Managed Agents to remove its runtime"}
POST …/open-managed-agents/resume            → {"enabled":true,"status":"starting",…}, then "online", same runtime_id
DELETE …/open-managed-agents {"expected_active_agent_ids":[]}         → 409 runtime_delete_plan_changed
DELETE …/open-managed-agents {"expected_active_agent_ids":["edefbfe7-…"]} → 200 {"configured":false,…}; agent runtime_id ""
```

## Cleanup

Only processes this run started were stopped, by their recorded pids: the two servers, and the OMA process group from `setsid`, which included its LiteBox `bwrap` children. Then the containers were removed:

```
$ kill -TERM <server pid>; kill -TERM -- -<oma pgid>
$ docker rm -f pr3-oma-db pr3-pgbouncer pr3-oma-pg
$ ss -ltn | grep -E ':284[2][0-9]'      # none
```

## Not verified

- The in-sandbox `acp-sandbox` harness, the sandbox service and kind. Only Pi on LiteBox ran, as in PR2.
- A PgBouncer with prepared-statement support turned off (`max_prepared_statements = 0`). Inferred, not run: pgx's prepared statements would fail there for every query, not only the lease's, and `default_query_exec_mode=simple_protocol` in `DATABASE_URL` would be the fix. The company's PgBouncer settings are unknown.
- `apps/docs` has no page for the new provider. The UI and its docs come with PR9.
- Qoder's supervisor still uses its advisory lock, as `docs/oma-runtime.md` scopes.
