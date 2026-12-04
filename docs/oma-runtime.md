# Open Managed Agents runtime for Multica v0.11.0 (design note)

Status: design draft, 2026-12-04. No code yet. Branch `feat/oma-runtime-v0.11.0`, from `security/v0.11.0`.

## Goal

Run Multica tasks on a self-hosted [open-managed-agents](https://github.com/openma-ai/open-managed-agents) (OMA) server instead of on pods created by the sandbox manager. Claude Code runs inside an OMA sandbox; the sandboxes come from the company's sandbox service (OpenSandbox-compatible API and execd, `../sandbox-service`). Every Multica feature an agent has today keeps working.

The bridge between Multica and OMA lives on the Multica side, as a runtime provider, the way Qoder Cloud does (`server/internal/qoderruntime`). Multica keeps the queue, the issue lifecycle and the identity of whoever asked; OMA runs the agent loop and the sandbox.

## Decisions

| Topic | Decision |
|---|---|
| Provider | A separate provider, `open_managed_agents`, shown as **Open Managed Agents**. Not a target option of `claude_managed`. |
| Agent | OMA harness `acp-sandbox` with `claude-acp`: Claude Code runs inside the sandbox. |
| Credentials in the sandbox | None, of any kind: no Git, LLM or Multica key, no Multica task token. The one exception, accepted: OMA's own lease-bound session token (and the runner's Work secret, which the agent process does not receive). |
| OMA changes | Made on the fork `Comet0322/open-managed-agents` (branch `feat/582-opensandbox-managed-launch`, managed launch for the OpenSandbox adapter at `6159358`), not upstream first. |
| LLM keys | The company LLM gateway keeps each person's key in its own database and picks it from the Multica task ID. OMA's inference proxy adds that ID as a header. |
| Git | One central git gateway (GitLab and Azure DevOps, both supported) does clone, push and merge requests with a bot account. It identifies the sandbox by where the request comes from, not by a credential (option A below). |
| Repositories | Nothing is mounted. The agent clones with `git` through the git gateway, from a URL the user gave, or one it finds by asking Multica MCP for the current project's repositories (e.g. from a keyword the user gave). The gateway allows only the task's project's repositories. |
| Multica features | All of them: issue runs, chat, squad leader, attachments, skills, and what agents do today through the `multica` CLI. |

## Architecture

The same diagram with Chinese labels and a legend, for a browser: [`oma-runtime-architecture.html`](oma-runtime-architecture.html).

```mermaid
flowchart LR
  subgraph M["Multica (fork, v0.11.0)"]
    Q["Issues and task queue<br/>mints task token"]
    P["Open Managed Agents provider<br/>bridge, lease-elected"]
    C["Task context API<br/>task token, or service key + task_id"]
    MM["Multica MCP /api/mcp<br/>the CLI as tools"]
  end
  subgraph O["OMA (Comet0322 fork)"]
    S["Sessions API / Environment Work<br/>metadata multica_task_id"]
    V["Vault per issue<br/>bearer = task token, rotated per run"]
    IP["Inference proxy<br/>+ x-oma-multica-task-id"]
    MP["MCP proxy<br/>+ vault bearer"]
    AD["OpenSandbox adapter<br/>managed launch, oma-session-id"]
  end
  subgraph X["Company services"]
    L["LLM gateway<br/>key per person, own DB"]
    G["git gateway<br/>smart HTTP + MR MCP, bot account"]
  end
  subgraph B["Sandbox pod, SA oma-sandbox: only OMA's session token"]
    CC["Claude Code (claude-agent-acp)<br/>git insteadOf → gateway"]
  end
  SS["sandbox service<br/>/v1/resolve"]
  H["GitLab / Azure DevOps"]
  A["Model provider"]

  Q -->|1 claim| P -->|2 session, vault, MCP| S
  S --> AD -->|3 allocate, launch| SS --> B
  CC -->|4 model calls| IP -->|task ID header| L --> A
  CC -->|5 MCP| MP -->|task token| MM
  MP -->|task token| G
  MM --> C
  CC -->|6 git, no credential| G -->|bot key| H
  G -->|7a mTLS SA + source IP| SS
  G -->|7b session → task| S
  G -->|7c service key + task_id| C
  S -->|8 events| P
```

1. The bridge claims a task: payload, task token (`mat_…`, bound to person, agent, task and workspace; deleted when the task ends), initiator.
2. It creates an OMA session: the issue's vault, MCP servers, metadata `multica_task_id`. No repository resources.
3. OMA allocates a sandbox through the sandbox service; the trusted launcher starts OMA's runner, which starts Claude Code.
4. Model calls go to OMA's inference proxy with OMA's session token; the proxy forwards to the LLM gateway with the task ID header; the gateway uses the requester's key.
5. MCP calls go to OMA's MCP proxy, which attaches the vault's bearer (the task token) outside the sandbox: Multica MCP for Multica operations, the git gateway's MCP for merge requests.
6. The agent finds repositories through Multica MCP (or takes a URL from the user) and runs plain `git`; the image's `insteadOf` rule sends company Git URLs to the git gateway, carrying no credential.
7. The git gateway identifies the caller: (a) the mTLS service account must be `oma-sandbox` and the source IP resolves through the sandbox service's `/v1/resolve` to a sandbox and its `oma-session-id`; (b) the OMA session's metadata gives `multica_task_id`; (c) the task context API, with the gateway's service key, gives the task's project repositories. Only those are allowed, pushes only to `multica/*`. Its MR MCP calls come through OMA's MCP proxy with the task token instead.
8. The bridge reads the session's events and reports messages and the result to Multica.

## Credentials

| Credential | Lives in | Reaches the sandbox? |
|---|---|---|
| Git bot key (GitLab, Azure DevOps) | git gateway | No |
| Each person's LLM key | LLM gateway's database | No |
| Model provider key | LLM gateway (OMA's model card points at the gateway) | No |
| Multica task token | OMA vault (per issue), attached by OMA's MCP proxy | No |
| OMA session token (`OPENMA_SANDBOX_TOKEN`, given to Claude Code as `ANTHROPIC_AUTH_TOKEN`) | sandbox; reaches only this session's model proxy, MCP proxy and sandbox API; dies with the execution lease (`packages/sandbox-gateway/src/sandbox-token-routes.ts:1-4`, `sandbox-token-authority.ts:50-54`) | Yes, accepted. The agent's Bash can read it. |
| OMA Work secret (`ANTHROPIC_WORK_SECRET`) | runner only; removed from the agent's environment (`packages/harness-runtime-acp/src/node-supervisor.ts:71-79`) | Runner only. Whether `@openma/common`'s spawner honours the removal is not verified. |

Variables in the agent's environment that look like credentials (seen on kind, scenario d):

- `ANTHROPIC_AUTH_TOKEN` and `HOSTED_INFERENCE_TOKEN`: the same value, OMA's session token (`oma_sbx_…`) under the names Claude Code and OMA's runner read. Issued by OMA per execution attempt; valid while that attempt holds its lease and the session is not archived; replaced on rotation, with no grace period (`packages/sandbox-gateway/src/sandbox-token-authority.ts:50-71`). It reaches only this session's model proxy, MCP proxy and sandbox API (skills, files, memory reads); other sessions, session events and Work lifecycle are refused (`sandbox-token-routes.ts`). Through the model proxy the task ID header is filled from this session's metadata and caller `x-oma-*` headers are dropped, so it cannot claim another task's ID; through the MCP proxy it acts as this task (that is its purpose).
- `CLAUDE_CODE_MESSAGING_TOKEN`: Claude Code's own, authenticating messages to its local UNIX socket (`CLAUDE_CODE_MESSAGING_SOCKET`) inside the pod. Not a network credential; it lets a process in the same sandbox inject a message into that Claude Code, which is already within the sandbox's trust boundary.

The task ID header only protects the LLM gateway if the gateway is reachable from OMA and not from the sandbox: a process in the sandbox that reached the LLM gateway directly could send any task ID. Required in deployment: the sandbox namespaces' NetworkPolicy allows egress to OMA and the git gateway only, and the LLM gateway accepts requests only from OMA's identity (Istio `AuthorizationPolicy` on OMA's service account).

Rules that follow:

- MCP servers are URL servers only. A stdio MCP server's `env` is copied into the sandbox verbatim (`packages/acp-runtime/src/sandbox-agent.ts:264-266`), so no credential may be configured on one.
- Hardening for later, on the OMA fork: a root-owned loopback shim in the runner that attaches OMA's token for the agent, so the agent holds none; and per-channel tokens instead of scope `all`.

## Git: identity by sandbox, not by credential (option A)

The sandbox holds nothing for git. The git gateway authenticates the caller by its network identity:

1. A request from a sandbox pod arrives at the git gateway. NetworkPolicy lets sandbox pods reach the git gateway and not GitLab or Azure DevOps.
2. **"A sandbox pod"**: Istio mTLS. A pod's identity is its service account, shared by every sandbox of a runtime in a namespace, so it proves the kind of caller, not which sandbox. The OMA runtime's pod template gets a dedicated service account (e.g. `sandbox`) used by nothing else, and the gateway accepts only that service account in the sandbox namespaces. Per-sandbox service accounts are ruled out: they would need RBAC on service accounts, and the sandbox service has pod permissions only.
3. **"Which sandbox"**: the source pod IP, resolved by the sandbox service, which records each sandbox's namespace, pod and pod IP in Postgres. New endpoint in `../sandbox-service` (branch `resolve`): `GET /v1/resolve?namespace=<ns>&ip=<ip>` → sandbox ID, client, runtime, service account, namespace, pod, metadata, generation, state. The recorded pod must be Running, not deleting, and the only pod with that IP. The OMA runtime's pods use the service account `oma-sandbox`, which no other runtime may share; the gateway requires the mTLS service account to equal the one in the answer. It is open only to a client marked as resolver, always reads the database (no cache: the service's gateway once had a pod-IP reuse bug from a 2 s cache), and answers only for a Running sandbox with a bound pod; anything else, including warm spares and paused sandboxes, is 404, i.e. deny. The gateway passes the namespace from the mTLS identity and the source IP.
4. **"Which task"**: OMA's OpenSandbox adapter already sends create metadata `{"oma-session-id": <session id>}` (`opensandbox.ts`, `sessionLabel`); the sandbox service keeps it service-side only, never on the pod. The session leads to `multica_task_id` (session metadata). Key on the sandbox ID, cross-checked against OMA's record of the session's runtime handle (`runtimeId`); use the metadata as the fast path. `sessionLabel` normalises to the Kubernetes label charset, at most 63 characters, which OMA's session IDs fit. No OMA change is needed.
5. The gateway asks Multica's task context API for the requester, the project and its repositories, then allows: read on those repositories; push only to `refs/heads/multica/<issue>-*`, no tag, no deletion; merge requests on those repositories, as the bot account.

Two authentication paths in one gateway: git's smart HTTP comes from the sandbox and is identified as above; the merge-request MCP is called by OMA's MCP proxy from the OMA server, so its source is not the sandbox, and it is identified by the task token OMA attaches from the session's vault. Both lead to the same task and the same repository rules.

Lifecycle: resume keeps the sandbox ID and metadata, with a new pod, IP and generation; a paused sandbox has no pod IP and resolves to nothing. Restore from a snapshot is a new sandbox ID, and the adapter sends the session metadata again. Deleted or expired sandboxes resolve to nothing.

Limits of the resolve step (sandbox-service review, `resolve` at `c3ad5fa`), accepted:

- mTLS plus the source address identify the runtime firmly; the exact sandbox is best effort. When a pod dies its IP is freed before the service's watch learns of it, so a new sandbox pod on the same node can resolve to the old sandbox for a few seconds (longer across a watch reconnect). Only a per-pod credential would close this; the exposure is another live task's repositories, for seconds.
- It holds only while nothing but the sandbox service creates pods in the sandbox namespaces: any pod given the `oma-sandbox` service account carries its mesh identity.
- A resolver key is scoped to the runtimes it fronts (`resolve_runtimes`, `[oma]` for the git gateway), and an answer carries the owning client and all sandbox metadata, so the key is a sensitive credential of the git gateway.

Limits, accepted with "no credential in the sandbox": any process in the sandbox, the agent's tools included, can push to the task's repositories, so the per-task repository list stays tight; and pod IPs are only as unforgeable as the CNI's anti-spoofing, with the mTLS service account check plus a fresh namespace-and-IP lookup as the floor. The gateway must see the real source IP behind its own sidecar (Envoy has it as the downstream remote address; what the application sees depends on the interception mode), to verify in the company mesh.

The agent clones itself, in the sandbox, with `git`. It uses the repositories' ordinary URLs: the sandbox image's system git configuration rewrites each company Git host to the gateway (`url."https://<git-gateway>/<host>/".insteadOf "https://<host>/"`), so a URL the user pasted or one Multica MCP returned works unchanged. The rewrite is not a credential; the sandbox cannot reach the Git hosts directly anyway. A URL outside the task's project is refused by the gateway.

Why not OMA's own egress: the OpenSandbox adapter does not offer credential egress (`packages/sandbox-adapter-opensandbox/README.md:163`), Node's egress is advisory (`packages/sandbox-egress/src/install.ts:36`), and the managed launch replaces the runner's environment, so its proxy variables would likely not reach git (inference). OMA's placeholder design keeps the token out of the sandbox too, but would need adapter work and still not confine traffic.

## The provider (bridge)

Built from `origin/feat/claude-managed-agents` (`server/internal/claudemanagedruntime`), which speaks the Managed Agents API that OMA implements (OMA's contracts are checked against `@anthropic-ai/sdk` `beta/*`). Its own net change is 125 files, +11,084 −199; a three-way apply onto `security/v0.11.0` conflicts in `packages/core/package.json`, `server/internal/handler/daemon.go` and `server/internal/handler/qoder_connection.go` only. Whether it builds on v0.11.0 is not checked. New code goes through `scripts/credscan` (commit `9eba02eaf`) and the security-scan SOP.

Changes against that branch:

| Area | Change |
|---|---|
| Provider | New provider `open_managed_agents`, its connection, Runtimes page and agent picker, beside `claude_managed`. |
| Connection | Base URL per connection. Accept an in-cluster `http://` OMA (refused today except on loopback, `http.go:101`); allowed by security. |
| Repositories | None mounted: drop repository resources, the one-repository limit (`prompt.go:88`), the `github.com`-only check and GitHub token files. The prompt tells the agent to clone with `git` and to find the project's repositories through Multica MCP. Report every merge request, not one `pr_url`. |
| Vault | One OMA vault per issue, its bearer (the task token) replaced at the start of each run. OMA reads vaults live on each call, so a follow-up run keeps its session. The task token is left out of the session-reuse fingerprint (metadata `multica_resources` today includes token digests, which would force a new session every run). |
| MCP | Attach Multica MCP and the git gateway's MCP as URL servers on the session, both with the vault's bearer. |
| Metadata | `multica_task_id` (read by OMA's inference proxy and by the git gateway path), workspace, issue, requester for audit. |
| Features | Carry over from the Qoder bridge: chat turns, squad leader turns, attachments in and files out. Custom skills, model and thinking overrides, custom env and args: map to OMA agents and skills where OMA has a counterpart, item by item. |
| Prompt | Tell the agent how to find and clone repositories (Multica MCP, then `git`), its branch names, and its Multica MCP tools instead of the CLI skills. |

Already compatible (spike): session create with metadata, events, `session.status_idle` and stop reasons, `env_`/`vlt_`/`agent_` ID formats on OMA's Node server.

## Multica side (fork)

- **Task context API** (`GET /api/task-context`): the requester, issue or chat session, project and the project's repositories, for one task. Two callers: with the task token and no parameter (Multica MCP, the git gateway's MR MCP, both reached through OMA's MCP proxy); and with a service key plus `?task_id=` (the git gateway's smart-HTTP path, which knows the task from the sandbox's session metadata but holds no token). Service keys are configured on the server as hashes (`MULTICA_TASK_CONTEXT_SERVICE_KEYS`), grant this endpoint only, and answer only for a claimed or running task.

### Multica MCP: the `multica` CLI as MCP tools

Agents use the `multica` CLI today with `MULTICA_TOKEN`, the task token. With no credential in the sandbox, the CLI cannot run there; its replacement is an MCP server in the Multica server, which the bridge attaches to each session as a URL MCP server.

- **Where:** a Streamable HTTP endpoint in the Multica server (e.g. `/api/mcp`), its own package (e.g. `server/internal/mcpserver`). The bridge is a client of it, nothing more.
- **Authentication:** `Authorization: Bearer mat_…`, attached by OMA's MCP proxy from the session's vault, through the existing auth middleware. Authorization and visibility are exactly what the agent has with the CLI today; no new permission logic.
- **Tools generated from the CLI** (PR5). The CLI is `package main` with global flag state, so each tool call runs the same `multica` binary as a separate process (shipped next to the server in the image), with only the caller's task token, the loopback server URL and an empty `HOME`; a hidden `multica describe-commands` prints the command tree, from which 188 tools are generated. Flags that read local files (`--file`, `--*-file`, `--*-stdin`, `--output-dir`, attachments) and `--server-url`/`--profile` are never offered, so a call can neither read the server's files nor send the token elsewhere; a test fails when a new flag looks like local input. Excluded beyond the planned list: `environment` (local daemon), `workspace switch`, `runtime profile set-path/unset-path` (local profile), `agent avatar` (local image).
- **Commands that touch local files** cannot run server-side, which does not see the sandbox:

| CLI | Replacement |
|---|---|
| `repo checkout` | Dropped. The agent clones with `git` through the git gateway, which checks it. `project resource` (listing the project's repositories) stays a tool. |
| Attachment download | The bridge (below). |
| Attachment upload, `skill import` from a directory | The bridge (below). |

**Attachments through the bridge.** The bridge runs server-side and can reach both Multica and OMA, so it moves files; neither side's credentials enter the sandbox.

- *Into the sandbox, before a run:* the bridge reads the issue's, comment's or chat message's attachments with the task token, uploads them to OMA's Files API and attaches them as `file` session resources under `/data/attachments/` (the Qoder bridge's pattern with Qoder Files).
- *Into the sandbox, during a run:* a Multica MCP tool returns a small attachment's content inline. Session resources attached mid-run may only appear at the next turn (OMA applies resource changes at turn or restart boundaries), so larger files wait for the next turn.
- *Out of the sandbox:* the agent writes the file under `/mnt/session/outputs/` and calls a Multica MCP tool (e.g. `attachment_upload(path, target)`) that records the intent: which file, attached to which issue, comment or reply. OMA collects outputs when the turn finalizes (`GET /v1/sessions/:id/outputs`); the bridge then uploads each recorded file to Multica with the task token and attaches it. No size limit beyond Multica's, no content through the model. Files written to outputs without a recorded intent are not uploaded.
- *Limits as built (PR7):* the collected outputs are flat, so only files directly in `/mnt/session/outputs/` can be uploaded and a skill is imported from a .zip or .skill archive, not a directory; a file is at most 25 MiB, a task carries in at most 20 files and 100 MiB; the bridge never persists the task credential, so a restart between the end of a turn and the upload leaves the intents settled as not uploaded (named in the reply) rather than risking a second upload.
- *Skill import from a directory:* the same outbound path, with a skill as the target.
- Uploads appear when the turn ends, not at the moment the tool is called; the tool's reply says so.

- **Skills and overrides** (PR10). The agent's skills, built-in ones included (`server/internal/service/builtin_skills`, e.g. `multica-platform`), go to OMA as skills, not into the prompt: each is a package uploaded once per content digest and pinned on the session next to the OMA agent's own skills, so a skill loads only when used. They still say `multica ...`; the prompt's one note maps a command to the tool of that name. The agent's model and thinking level become the session's model and effort. Only the settings a local CLI takes are refused, at save and at run, each named: custom env, custom args, per-agent or workspace MCP servers, service tier.
- **Dependency:** the fork has no MCP library today; add one (preferably the official `github.com/modelcontextprotocol/go-sdk`), listed among the fork's changes and covered by the security scan.

## OMA side (fork)

- Already there: managed launch for the OpenSandbox adapter (`6159358`, by the sandbox-service session).
- **Inference proxy header** (done: fork branch `feat/inference-session-metadata-headers`, `179cc90`): the model card's `custom_headers` carries templates, e.g. `"x-oma-multica-task-id": "{{session.metadata.multica_task_id}}"`; only the inference proxy fills them, from the session's metadata, and omits the header when the key is missing, not a string, over 1024 characters or contains CR/LF. Only `x-oma-*` names may carry templates; the proxy drops caller `x-oma-*` headers (`packages/inference-proxy/src/index.ts:195-202`), so the sandbox cannot forge another task's ID. Only the in-sandbox (`acp-sandbox`) path sends them, not host harnesses such as Pi. Confirmed: neither in-sandbox token can change session metadata (only `POST /v1/sessions/:id` with a workspace key can).
- **Reliability fixes, done** (pushed, stack top `9409696` on `fix/opensandbox-work-reconnect`): an OMA restart fails in-flight turns cleanly and the session continues; an early-exiting harness fails only its turn (no `write EPIPE` crash); a Work sealed for another `PUBLIC_BASE_URL` is skipped, not stopped, so a rolling URL change cannot kill Work (its turn stays pending until a matching host takes it; the bridge's run deadline cancels it); a Work whose session or environment is gone is stopped; finalization failures are logged; a `registry:` agent uses the image's harness.
- Nothing for git option A: the adapter already sends `oma-session-id` as create metadata.

## Sandbox image

Built in the spike (`oma-sandbox-claude:spike`): `node:22-slim`, git, `@agentclientprotocol/claude-agent-acp@0.94.0`, the trusted launcher at `/opt/oma-managed/launcher.mjs` and OMA's bundled runner `node-work-item-cli.js`, both root-owned; plus, from stage 2, a runner wrapper that sets `PATH` and `/mnt/session/outputs` owned by the pod's user. The OMA agent may use `registry: "claude-acp@0.94.0"` once the image's `OPENMA_ACP_HARNESSES` pins the same id and version (OMA fork `6779975`); nothing is installed at run time. OMA server: `SANDBOX_PROVIDER=opensandbox`, `OPENSANDBOX_MANAGED_LAUNCHER`, `OPENMA_WORK_RUNNER_COMMAND`, `OPENMA_ACP_HARNESSES`, `PUBLIC_BASE_URL` reachable from the sandbox, `PLATFORM_ROOT_SECRET` set before any model card is created.

## Spike (2026-12-04)

- **Stage 1, done**: Multica (`feat/claude-managed-agents` 12d37b54a) → standalone bridge, unmodified → OMA main-node b51ca89 on Postgres with LiteBox and the Pi harness. An issue went `todo` → `in_review` in about 10 s with the VM's output as the agent's comment; session metadata carried `multica_task_id`.
- **Stage 2, done** (session "sandbox-manager-c6"): Claude Code (`acp-sandbox`) on OMA fork `6159358` through the sandbox service on kind, pods non-root (uid 1000). At b51ca89 this was impossible: only E2B implemented managed launch (`node-session-sandbox.ts:603`; upstream #582).
  - A direct OMA session ended with `end_turn`; Bash in the pod ran.
  - A Multica issue through the unmodified standalone bridge went `todo` → `in_review` in 15 s.
  - A follow-up comment on the same issue completed in 10 s on the same OMA session, and Claude Code remembered the earlier turn: ACP session resume works.
  - Cancelling the Multica task during a `sleep 300` left the session idle within 6 s, and the sandbox's processes were gone seconds later.
  - **One interrupt per cancellation.** OMA needs about 3 s after the process dies to finalize the interrupted turn, and every further `user.interrupt` makes it reject that finalization (`work-finalize 409 rejected turn_revision`), leaving the session `running`. The bridge records when OMA accepted an interrupt in the cleanup entry (journaled), only reads the session's status for 60 s (`cancelSettleWindow`), and then sends one more, each later window twice as long (at most 8 times). A refused or unconfirmed interrupt is still retried on the next tick after the status is checked.
  - **An OMA restart mid-run loses the run.** Stopping OMA SIGTERMs the runner; after the 90 s lease a new runner starts, exits with "Work finalization failed", and the task fails with `retries_exhausted`. The reconnect path never runs. Defects reported to the OMA fork's owner.
- Workarounds the stage-2 run needed, to carry into the image and agent configuration until the OMA fork fixes them:
  1. The runner's environment has no `PATH` (neither the dispatcher's Work spec, `node-environment-work-worker.ts:290`, nor the launcher sets one): `#!/usr/bin/env node` harnesses exit 127 and Claude Code's Bash finds no commands. A wrapper sets `PATH` before loading the runner.
  2. `/mnt/session/outputs` must exist and be writable by the pod's user, or finalization fails ("Sandbox failed to enumerate Session outputs"). The image creates it, owned by uid 1000.
  3. The OMA agent names the preinstalled harness by `command`/`args` matching `OPENMA_ACP_HARNESSES`. A `registry:` agent ignores the inventory and runs `npm install`, which the sandbox's NetworkPolicy blocks.
  4. OMA must listen on a port the sandbox namespace's egress allows, and `PUBLIC_BASE_URL` must be that address.
- Bridge observation: changing the base URL makes the standalone bridge refuse its state directory ("belongs to a different bridge configuration"); a fresh one registers a new runtime ID, and Multica agents must be rebound. The server-managed provider must keep the runtime ID stable when a connection's base URL changes.

## Capacity and availability

- **An OMA restart fails the turns in flight.** With the OMA fork's fix the failure is clean: the turn ends `retries_exhausted`, the session keeps working, and the bridge resubmits the turn once. The same turn cannot survive a restart: the in-sandbox runner treats a broken connection to OMA as fatal (its Work inputs feed and turn finalization), shown on kind on 2026-12-04. Survival would need the harness runtime to retry its Work transport and the model calls to ride out the gap; not planned.

- **Planning errors are sorted.** A claimed task that cannot be planned fails at once when the cause would repeat: a refused setting, or a 4xx answer other than 408 and 429. An answer of 5xx, 408 or 429, a transport error or a deadline keeps the task claimed instead: planning is retried with a backoff (5 s doubling to 60 s, or the server's Retry-After), the task's prepare lease is renewed every 15 s so Multica's five-minute dispatch timeout does not fail it, and it counts against `max_concurrency`. The run's timeout, counted from the claim, ends the retries; the task then fails with the last error. Kept tasks live in memory: after a bridge restart Multica hands them out again once the lease lapses. Attachment transfers, in and out, get their own 5-minute budget outside the 30 s step deadline (a task carries at most 100 MB in, about 0.7 MB/s each way) and heartbeat while they run.
- The bridge runs at most `max_concurrency` tasks per connection; the rest wait in Multica's queue. OMA claims work FIFO across tenants. Nothing balances workspaces the way the sandbox manager's policy does.
- Server-managed bridges are safe with several Multica server replicas. Every replica starts the supervisor, and a Postgres session advisory lock elects one (`pg_try_advisory_lock(71243, 8191)` for Qoder, `(71243, 8192)` for Claude, `handler/qoder_connection.go:388`, `claude_connection.go:397`; the same in v0.11.0); losers retry every 5 s. The bridge journal is stored encrypted in `cloud_agent_connection`, so failover resumes from the database. Task claims are row-locked (`FOR UPDATE SKIP LOCKED`). That lock needs a direct or session-pooled database connection; the company's Multica database goes through PgBouncer, pool mode unknown, and in `transaction` mode two replicas could both run the bridge and overwrite each other's journal.

The `open_managed_agents` supervisor therefore does not use an advisory lock. It holds a lease row (`owner_id`, `lease_until`), renewed by the holder and taken over when it expires, which is correct in any PgBouncer mode and shows who leads. Qoder and Claude Managed Agents are out of scope here.

## Who does what (2026-12-04)

Three agent sessions, one repository each; the lead session coordinates.

| Session | Owns |
|---|---|
| Lead ("評估以 Open Managed Agents 取代 sandbox manager") | This note; the Multica fork (provider, task context API, Multica MCP) |
| "Agent sandbox runtime 設計與權限" | `../sandbox-service` (`/v1/resolve`, the OMA runtime's service account); the OMA fork (managed launch, inference proxy header) |
| "sandbox-manager-c6" | The stage-2 end-to-end run (done 2026-12-04; kind released) |

## Plan

1. Backport `feat/claude-managed-agents` onto `security/v0.11.0`; build; tests; credscan.
2. Provider `open_managed_agents`: connection, base URL, lease-row supervisor, per-issue vault, MCP attachment, metadata.
3. Multica fork: task context API, Multica MCP.
4. OMA fork: inference proxy metadata header.
5. Sandbox service: `GET /v1/resolve` and a dedicated service account in the OMA runtime's pod template. git gateway: accept that service account, resolve the source IP, check the task's repositories, push and MR rules.
6. Carry over chat, squad leader and attachments; map skills and overrides.
7. End to end on the sandbox service: issue run, follow-up, cancellation, push and MR on GitLab and Azure DevOps, chat.

## Open

None at the moment.

Settled 2026-12-04: the `open_managed_agents` supervisor elects its leader with a lease row, not an advisory lock, because the company's database goes through PgBouncer.

Settled 2026-12-04: the git gateway can see the caller's real source IP with an Istio configuration change.

Settled 2026-12-04: the cluster has Istio mTLS, so the git gateway uses the source pod's mTLS identity; in-cluster plain HTTP between Multica and OMA is allowed (the provider's connection accepts an in-cluster `http://` base URL).
