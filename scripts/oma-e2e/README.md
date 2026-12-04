# OMA end-to-end harness

Brings up the whole Open Managed Agents path on the local kind cluster and runs the PR6 scenarios against it (`docs/oma-runtime-plan.md`, PR6 a–f). The harness is rerunnable: every step reuses what is already there.

```
Multica server (host) ── provider ──> OMA main-node (host, :8792) ── OpenSandbox API ──> sandbox-service (kind)
                                         │  model calls                                     │
                                         └──> LLM gateway stand-in (host) ──> Anthropic      └─ sandbox pod (sbx-b): Claude Code over ACP
                                                                                                    │ git (insteadOf)
                                              git gateway stand-in (kind, ns oma-e2e) <────────────┘
                                                 ├ GET /v1/resolve (sandbox-service), GET /v1/sessions/{id} (OMA)
                                                 ├ GET /api/task-context?task_id= (Multica, service key)
                                                 └──> GitLab sim (gitlab.sim:8929, through a host relay), bot token
```

## Prerequisites

- The kind cluster `sandbox-dev`, with the current kubectl context `kind-sandbox-dev`. The cluster is shared: agree with whoever is using it before `up.sh`.
- Sibling checkouts next to this repository:
  - `../sandbox-service`: the newer of `resolve` and `main` is used.
  - `../oma-opensandbox-managed`: the OMA fork; its newest local branch other than `main` is used.
  - `../multica-oma-runtime`: the default Multica to build.
- The GitLab sim, `../../multica-gitlab-sim`. Its `secrets/root.token` sets up the repositories, and `secrets/agent.token` is the git gateway's bot token.
- The model key in `~/.config/multica-sandbox/anthropic-key` (the key only, mode 0600). Only the LLM gateway stand-in reads it.
- `docker`, `kubectl`, `node` (22 or newer), `pnpm`, `go`, `jq`, `curl`, `git`, `openssl`, `setsid`.

No key is written into this repository. Generated secrets, worktrees, ids and logs live in the state directory, which defaults to `../oma-e2e-state` (`OMA_E2E_STATE`).

## Usage

```sh
scripts/oma-e2e/selftest.sh            # the two stand-ins on the host, no kind needed
scripts/oma-e2e/up.sh [MULTICA_WORKTREE] [--take-kind]
scripts/oma-e2e/run.sh a               # one scenario through a Multica issue
scripts/oma-e2e/run.sh e --direct      # the same check driving OMA sessions directly
scripts/oma-e2e/down.sh [--purge]
```

`up.sh` refuses to deploy when sandbox-service is already on the cluster and this harness did not put it there. Pass `--take-kind` only once the cluster's owner agrees: it then removes the other deployment first (its Postgres password and keys would not match this checkout's). `down.sh` stops only what the harness started. It leaves other port-forwards alone, `multica-test`'s among them.

Overrides:
- `OMA_E2E_OMA_REF` and `OMA_E2E_SANDBOX_SERVICE_REF` pin the OMA and sandbox-service versions.
- `OMA_E2E_MODEL` picks the model.
- `OMA_E2E_TASK_CONTEXT_FAKE=0` turns off the git gateway's fake mode.
- `MULTICA_AGENT_ID` or `OMA_E2E_AGENT_CONFIG` set the Multica agent the scenarios use.

## Scenarios (`run.sh`)

| | Check | Evidence printed |
|---|---|---|
| a | An issue goes to `in_review` with the agent's comment; it fails above 30 s (baseline 15 s) | session, stop reason, issue status, comment, seconds |
| b | A follow-up comment runs in the same OMA session and the agent remembers the first turn | both session ids, the answer |
| c | Cancel (Multica) or `user.interrupt` (direct) during `trap '' TERM; sleep 300` (a tool that ignores SIGTERM): the process is gone, the OMA session returns to `idle`, and the next comment (direct: message) on the same issue completes | pod, seconds until the process is gone and until idle, `user.interrupt` events in the session, the work-finalize outcomes from OMA's log, session status (with the log and pod logs when it is not idle), the next task's status and reply. The issue's description is replaced before the next comment, or the agent runs `sleep 300` again |
| d | `env` in the agent's Bash holds no `mat_` token, no `sk-ant-` key, no provider key value and no OMA API key value | variable count, credential-like names (names only), each check |
| e | The project's repository clones through the git gateway, which logs it with the pod's IP; a repository outside the project is refused | pod IP, files in the pod, the gateway's allow and deny lines |
| f | The LLM gateway received `x-oma-multica-task-id` with the run's task id | request count, one sample line |
| a1 | Like a, but the agent posts nothing itself: the bridge posts the reply and the issue goes to `in_review` within 30 s | status, comments, seconds |
| g | A Multica agent with a custom skill answers with the skill's code word and a control agent without it does not; an agent with a model override runs its OMA session and model calls on that model (Multica only) | replies, session skills, session model, model per LLM request |
| h | An issue with a PNG: the agent gives its size and colours, having read the PNG from `/data/attachments` (its tool calls show the path and no `attachment_download`); the agent writes `/mnt/session/outputs/e2e-report.md` and calls `attachment_upload`: the file is attached with its content (Multica only) | reply, session file resources, the pod's `/data/attachments`, the tool calls, attachment list and content |
| i | A two-turn chat: turn 2 recalls turn 1, in one OMA session (Multica only) | both replies, the chat's tasks and sessions |

Scenarios a1, g, h and i run through Multica only. Without `--direct`, scenarios need a Multica agent on an `open_managed_agents` runtime (PR3) and, for e, the task context API (PR4). Until then they FAIL with that reason.

With `--direct`, `run.sh` creates OMA sessions itself, with a generated `multica_task_id`. For e, it also puts the task context in session metadata (`e2e_fake_task_context`), which the git gateway accepts only in fake mode.

## The stand-ins

- **git gateway** (`gateways/git-gateway.mjs`): a Deployment in namespace `oma-e2e`. It runs in the cluster because pod-to-pod traffic keeps the source IP, while traffic leaving kind for the host is SNATed to the node. For each smart-HTTP request it:
  1. resolves the source IP through sandbox-service;
  2. finds the task through the OMA session's metadata;
  3. reads the task's repositories from Multica (or, in fake mode, from session metadata);
  4. allows only those repositories (Multica answers 200 only for a live task, `dispatched` or `running`). Pushes are allowed only to `refs/heads/multica/*`, with no tags and no deletions.

  It then proxies to GitLab with the bot token through a host relay (`gateways/tcp-relay.mjs`), because GitLab listens on 127.0.0.1 only. One JSON line per decision goes to `kubectl -n oma-e2e logs deploy/git-gateway`. Kind has no Istio, so the mTLS service-account check is skipped; every line says so.
- **LLM gateway** (`gateways/llm-gateway.mjs`): host, 127.0.0.1:18795. It is the model card's `base_url`, and the model card's `custom_headers` template is `x-oma-multica-task-id: {{session.metadata.multica_task_id}}`. It logs the header, replaces the credentials with the key from the key file, and forwards to Anthropic. Its log is `$OMA_E2E_STATE/logs/llm-gateway.log`.
- **Sandbox image** (`image/Dockerfile`): Claude Code over ACP (`claude-agent-acp` 0.94.0), OMA's trusted launcher and Work runner (both root-owned), and the system git setting `url."http://git-gateway.oma-e2e.svc.cluster.local:8080/gitlab.sim:8929/".insteadOf "http://gitlab.sim:8929/"`.

## Ports

| | |
|---|---|
| OMA | 8792. The oma runtime's pods may reach the kind gateway only on 8792 (sandbox-service egress per runtime); the harness adds the git gateway for them |
| Multica | 28090 |
| LLM gateway | 18795 |
| GitLab relay | `<kind gateway>:18929` |
| sandbox-service gateway port-forward | 18091 |
| Postgres | 25443 (OMA), 25444 (Multica); containers `oma-e2e-pg`, `multica-e2e-pg` |
