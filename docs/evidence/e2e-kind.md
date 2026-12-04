# End-to-end evidence on kind, through Multica

Run 2026-12-04, kind cluster `sandbox-dev`, no `--direct`. Every scenario goes through a Multica issue or chat, an agent on the `open_managed_agents` runtime, OMA, a sandbox-service pod and Claude Code over ACP. The model key lives only in the LLM gateway stand-in. No key, token or `mat_` value is in this file.

## Versions

| Part | Version |
|---|---|
| Multica (`oma/final`) | `a64a01539` (the stack head, `b01537e94` plus one test-only commit) |
| OMA fork, `fix/opensandbox-work-reconnect` | `b0360e60c` for scenarios a to i; `6207ea7f1` (b0360e6 plus three review fixes to the cancel path) for the rerun of c and b |
| sandbox-service `main` | `5416b23ff` |
| Harness, `oma/e2e-harness` (`scripts/oma-e2e/`) | `831d90570` (scenarios a, a1, b, c, d, e, f, g, h, i) |
| Sandbox image | `oma-e2e-sandbox:b0360e60c8d1`, `oma-e2e-sandbox:6207ea7f1326` (Claude Code over `claude-agent-acp` 0.94.0, procps) |
| Model | `claude-sonnet-5-5` through the LLM gateway; `claude-haiku-4-5` for the override agent |

Settings: `OMA_E2E_TASK_CONTEXT_FAKE=0` (scenario e used Multica's real task context API), `MULTICA_PUBLIC_URL=http://127.0.0.1:28090`, one Multica agent bound to one OMA agent.

## Result

| | OMA commit | Result | In one line |
|---|---|---|---|
| a | b0360e6 | **FAIL** (product) | The agent's comment arrived through Multica MCP, but the issue stayed `in_progress`; 42 s |
| a1 | b0360e6 | **FAIL** (product, perf) | The issue reached `in_review` with the reply comment; 38 s, limit 30 s |
| b | b0360e6, 6207ea7 | PASS | Follow-up ran in the same OMA session and remembered the word |
| c | b0360e6, 6207ea7 | PASS | Cancel through Multica stopped `sleep 300` in 2 s and 4 s |
| d | b0360e6 | PASS | No `mat_`, `sk-ant-`, provider key or OMA key in the agent's `env` |
| e | b0360e6 | PASS | Git gateway allowed the project's repository and refused the other, with the pod IP |
| f | b0360e6 | PASS | The LLM gateway saw `x-oma-multica-task-id` of the run |
| g | b0360e6 | PASS | Custom skill code word came back, the control did not; the override model ran |
| h | b0360e6 | PASS | The agent gave the PNG's size and colours; its file landed on the issue (but see product finding 3) |
| i | b0360e6 | PASS | Chat turn 2 recalled turn 1, one OMA session |

Scenario a1 is new: a without the agent posting a comment itself, so that it measures the `in_review` transition and the time apart from the MCP comment.

Perf for a, the plan's number: **42 s** (a, with the agent posting through MCP) and **38 s** (a1). Baseline 15 s, limit 30 s. Both exceed the limit. See product finding 2 for what the time is.

## Evidence per scenario

Full per-scenario output: `../oma-e2e-state/logs/b0360e6/run-<s>.out` (`../oma-e2e-state/logs/6207ea7/run-c.out`, `run-b.out` for the rerun).

### a. FAIL: issue not `in_review` after the agent's own comment

```
FAIL a: issue not in_review
  session session_U21_w44y6lElH7MDu_HLq task 01a23e95-2fcd-77ad-bc9b-c1107f9e8bac stop=completed in 42s
  agent: done
  issue status in_progress
  agent comments: ["e2e-ok-11469"]
  comments carrying the token (posted through Multica MCP): 1
```

The agent ran `echo` in Bash and called `mcp__multica__issue_comment_add` (a Multica MCP tool): the comment is there. The task is `completed`, the issue is `in_progress`. Activity log of that issue: `status_changed todo -> in_progress` (source `open_managed_agents`), then `task_completed`; no `in_review`. Product finding 1.

### a1. FAIL on perf only

```
FAIL a1: slower than 30 s
  session session_dSgWDc-As2_CJuKsSlS4Q task 01a23e95-d7ed-754b-a8e8-517ea612310d stop=completed in 38s
  issue status in_review
  agent comments: ["e2e-ok-3602"]
  perf: 38s to done (baseline 15 s, limit 30 s)
```

### b. PASS

```
PASS b: follow-up reused session session_hKR1EnJ3v0YWZJ3NnPKAM and remembered
  session session_hKR1EnJ3v0YWZJ3NnPKAM task 01a23e96-704e-7a7b-a09c-c20e208532e2 stop=completed in 38s
  follow-up session session_hKR1EnJ3v0YWZJ3NnPKAM stop=completed agent: word26178
```

On 6207ea7: `PASS b: follow-up reused session session_WQK3NFQfg6G2chzIeFQwg and remembered`.

### c. PASS, on both OMA commits

```
b0360e6:  sleep 300 running in pod dev-890a57204b
          cancel task 01a23e97-3946-74c6-90b5-0c1b0153c228: HTTP 200
          sleep gone after 2s: yes
          task status cancelled
6207ea7:  sleep 300 running in pod dev-ad0bea67bf
          cancel task 01a23ea3-2d7a-767a-94bf-c5b9f8597140: HTTP 200
          sleep gone after 4s: yes
          task status cancelled
```

Both runs read the OMA session right after the sleep was gone: `status running, last stop null`. The harness does not wait for the session to settle, so it is not shown that the session returns to `idle` (the run log's earlier kind run saw idle in 10 s).

### d. PASS

```
pod dev-3e97a9d406: 39 variables in the agent's Bash
credential-like names: ANTHROPIC_AUTH_TOKEN CLAUDE_CODE_MESSAGING_TOKEN HOSTED_INFERENCE_TOKEN
absent: a Multica task token (mat_)   absent: an Anthropic key (sk-ant-)
absent: the provider key's value      absent: the OMA API key's value
```

### e. PASS, real task context API

```
agent: allowed_exit=0 denied_exit=128
sandbox pod dev-7ba6e1420c ip 10.244.0.161
allowed repo cloned: yes; denied repo absent: yes
gateway allow: {"decision":"allow","src_ip":"10.244.0.161","session":"session_T0wsiny-…","task":"01a23e98-5570-…","repo":"company/oma-e2e-allowed.git","service":"git-upload-pack","context_source":"multica task-context"}
gateway deny:  {"decision":"deny","src_ip":"10.244.0.161","repo":"company/oma-e2e-denied.git","reason":"repository not in the task's project"}
```

### f. PASS

```
LLM gateway requests carrying x-oma-multica-task-id=01a23e98-f730-77c9-9e24-a3b8918355a6: 2
other requests in the window: none
sample: {"method":"POST","path":"/v1/messages?beta=true","model":"claude-sonnet-5-5","x_oma_multica_task_id":"01a23e98-f730-…","status":200,"ms":1530}
```

### g. PASS

```
skill agent replied: ZEPHYR-2876; its OMA session skills: ["skill_Q8pzqXxUbyhn02hg3pVIM","skill_DjEE3hm_hqf8GUq2PyoeW"]
control agent (no skill) replied: no skill
OMA session: {"model":null,"agent_model":{"id":"claude-haiku-4-5"}}
model of the LLM requests for task 01a23e9d-a07b-7010-8bf9-3bcbba1090bb: 2 claude-haiku-4-5
```

The prompt told both agents to answer only from a skill of their own and not to use Bash or Multica tools. Without that sentence, an earlier control run found the skill through Multica MCP (`skill_get`) and answered with the word: a Multica agent can read workspace skills by tool. The model override shows in the session as `agent.model` (not in a top-level `model` field), and every model call of the task went to `claude-haiku-4-5` (the LLM gateway logs the model).

### h. PASS (with finding 3)

```
PNG e2e-probe.png (40x30, left half red, right half blue), attachment 01a23e9f-cbbd-…
agent: The image e2e-probe.png is 40x30 pixels and is split into two halves, red on the left and blue on the right.
  I couldn't read it from /data/attachments/ because that directory doesn't exist here, so I downloaded it through the Multica att[achment tool]…
OMA session resources: [{"type":"file","mount_path":"/data/attachments/e2e-probe.png","file_id":"file_r64bQd8YY6z7PzJ3pgtCs"}]
pod dev-02af95acd8: ls /data/attachments: No such file or directory
report run: session session_RER9dU0gA4IaqEMBJiJsq task 01a23ea0-7498-… completed in 43s
issue attachments: [{"filename":"e2e-report.md","uploader_type":"agent","size_bytes":17}]
attachment content: e2e-report-10295
```

The agent wrote `/mnt/session/outputs/e2e-report.md`, called `attachment_upload` (target issue), and the file is on the issue with the agent as uploader and the content it wrote.

### i. PASS

```
turn 1 (39s): OK
turn 2 (12s): tangerine29879
chat tasks: 01a23e9a-d2ec-…|completed|session_vqyYCR97t_kbMwpWqxxuR  01a23e9b-6984-…|completed|session_vqyYCR97t_kbMwpWqxxuR
OMA sessions used by the chat: 1
```

## Product findings

**1. An agent that comments during its run is left `in_progress` (Multica, `server/internal/service/qoder_issue_lifecycle.go`).**
`syncQoderIssue` moves the issue to `in_review` at completion only when the issue's `revision` equals the one recorded at claim. Every comment insert bumps `issue.revision` (`pkg/db/queries/comment.sql`, the touch CTE). The agent's own `issue_comment_add` therefore breaks the match, and the issue stays `in_progress`. The reply comment that the bridge posts at completion does not (a1 reached `in_review`). The OMA prompt (`omaruntime/prompt.go`) does not tell the agent to set the status itself, which PR6's Pi run did (it set the status through MCP). Result: the plan's scenario "issue to `in_review`, comment posted by the agent through Multica MCP" does not hold as written. Logs: `../oma-e2e-state/logs/b0360e6/run-a.out`, `multica.log`.

Fixed in migration 690 (`advance_run_issue_revision`) and `lockQoderIssueFirst`: the revision the run owns now follows the run's own writes (comments, status and field changes through its task token) and stays behind on anyone else's. A daemon-run agent never met the check: the server does not move its issue at completion, the agent sets `in_review` itself through the CLI (`multica issue status`). An agent that sets the status itself still wins here too: the transition only moves an issue that is still `in_progress`. Tests: `TestQoderIssueLifecycleOwnWrites`, `TestQoderIssueCompletionLocksIssueBeforeTask`.

**2. The first model call starts 25 s after the turn starts, because Claude Code takes 25 s to connect to the Multica MCP server.**
With the MCP server unreachable (503) a run took 15 to 18 s; with it working, 38 to 42 s. Claude Code's own MCP log in the pod (`../oma-e2e-state/logs/claude-mcp-log-25s-connect.jsonl`):

```
00:52:19.889Z  Starting connection with timeout of 30000ms
00:52:44.905Z  Successfully connected (transport: http) in 25021ms
               ... "protocolEra":"modern","negotiatedProtocolVersion":"2026-07-28"
00:53:15.910Z  subscriptions/listen re-open attempt 1 failed ... (REQUEST_TIMEOUT)
00:53:15.929Z  Connection error: SdkHttpError ... (CLIENT_HTTP_NOT_IMPLEMENTED)
```

The first LLM request of the run follows the connect by about 0.8 s. The OMA proxy log and Multica's request log show two quick POSTs (200, under 10 ms) at the start, then nothing for 25 s, then `notifications/initialized` (202) and `tools/list`. The 25 s is therefore a wait inside the client's handshake, not server work. Inferred, not isolated: Claude Code 2.1.303 first tries the newer MCP protocol era (2026-07-28), which the Multica handler (`go-sdk` v1.9.0, stateless, JSON responses) or the OMA MCP proxy does not answer, and the client falls back after about 25 s. The 38 s of a1 minus 25 s is 13 s, close to the 15 s baseline. A fix belongs to whichever side drops the newer handshake; the cost is paid by every fresh session.

Isolated afterwards (branch `oma/fix-mcp-connect`, no kind): Claude Code 2.1.303 connects to `/api/mcp` directly in 34 ms, so the Multica handler answers the 2026-07-28 handshake. The client sends `server/discover`, then `subscriptions/listen` (a POST answered as an SSE stream whose first event acknowledges the listen), then `tools/list`, and reports the connection ready only after the acknowledgement. It opens the listen because the server advertised `tools.listChanged` (the go-sdk default once a tool is added), although the tool set never changes. A proxy that buffers whole response bodies never passes that first event on: OMA's MCP proxy does, whenever access-loss hooks are bound (`forwardMcpProxyTarget` `finish()` calls `response.text()`). A buffering stand-in proxy between the same client and Multica reproduced `connected in 25009ms` with `notifications/cancelled` (the 202) after 25 s. Multica now advertises `tools: {}` (no `listChanged`); the client then sends no listen, and the same client through the buffering proxy connects in 10 ms. The OMA proxy still buffers any streamed MCP response, which another server with `listChanged` would hit.

**3. Session file resources are not mounted in the sandbox pod (sandbox-service `deploy/dev/oma-pod.yaml` or OMA).**
PR7 mounts attachments as OMA file resources at `/data/attachments/<name>`. The session holds the resource (above), but the pod has no `/data`: the pod runs as uid 1000 (`runAsNonRoot`), the root is owned by root, and `oma-pod.yaml` mounts volumes only at `/workspace`, `/oma` and `/mnt/session/outputs`. The agent noticed and fetched the PNG with the Multica `attachment_download` tool, so the scenario passed through a fallback. No error showed in the run's output or the session. A production pod template needs a writable `/data` (a volume), or OMA has to fail the run.

**4. Not product: capacity.** The oma runtime allows 4 sandboxes and an idle session keeps its pod (known, in the run log). Runs started while earlier sessions of mine were idle hung with the Work reserved and never acknowledged (240 s `running`). The harness now deletes each run's OMA sessions. Not repeated after that.

## Harness fixes (`oma/e2e-harness`, `test(oma-e2e): ...`)

| Commit | Fix |
|---|---|
| `bc44137b5` | The default connect route's braces closed the parameter expansion early, so the PR3 connection call hit a malformed path. `migrate` ran in the harness checkout and used its older migrations (no PR3 lease table), so it now runs in the Multica checkout |
| `b11e0f897` | Build the `multica` CLI next to the server: `/api/mcp` runs it, and without it answered 503 |
| `ad712243f`, `c5903da3c` | Scenarios a1, g, h, i; the LLM gateway logs the request's model (and drops `transfer-encoding` after buffering the body); Multica uploads go to `$ST/multica-uploads`; Multica runs delete their OMA sessions on exit |
| `ba5efe9b3`, `a957a3287` | Scenario c found the `sleep` only by luck (`procs \| grep -q` under `pipefail`); it also deletes its session |
| `8dbea5ef3` | The git gateway compared Multica's task-context `host` (no port) with `gitlab.sim:8929`, so it denied the project's own repository |
| `5ef08845c`, `6f27bffdc`, `9d8ef1add` | Scenario g: skill text through `printf %b`, a control that cannot read the skill through Multica tools, sessions released between parts, the model read from the session's agent snapshot |
| `44d1882d3`, `19afdb7be`, `831d90570` | Scenario h: titles carry the time (the duplicate-issue guard refused reruns), shows the session's file resources; README |

## Logs

All under `../oma-e2e-state/logs/` (relative to the Multica checkouts, next to `multica-oma-e2e`):

- `b0360e6/run-a.out` ... `run-i.out`, `summary.txt` (the pass on OMA b0360e6; `run-g.out` and `run-h.out` are the reruns after harness fixes)
- `6207ea7/run-c.out`, `run-b.out` (the rerun on OMA 6207ea7)
- `up-final6.out`, `up-6207ea7.out`, `down-final.out`
- `multica.log`, `oma.log`, `llm-gateway.log`, `sandbox-service-up.log`, `multica-migrate.log`
- `claude-mcp-log-25s-connect.jsonl` (finding 2)
- Git gateway decisions: `kubectl -n oma-e2e logs deploy/git-gateway` (the namespace is deleted by `down.sh`; the e lines above are its output)

Everything the harness started is stopped (`down.sh`): no listener on its ports, the `oma-e2e` namespace and sandbox-service are removed, and the two Postgres containers are stopped. Scenario outputs and logs stay in the state directory.

## Related kind evidence in the other repositories

| Proof | Repository, branch, commit | File |
|---|---|---|
| Cancel returns the session to idle and the next message works (OMA `6207ea7`) | `Comet0322/open-managed-agents`, `wip/opensandbox-work-idle-exit`, `d830d85` | `docs/evidence/kind-cancel-idle-6207ea7.md` |
| File resources placed at `/data/attachments`; a file OMA cannot place yields one `session.warning` (OMA side) | `Comet0322/open-managed-agents`, `wip/opensandbox-work-idle-exit`, `8efb2e4` (fix `26567da`) | `docs/evidence/kind-file-resources.md` |
| `oma` pod template volumes at `/data` and `/mnt/session/uploads` (sandbox-service side) | sandbox-service `main`, `4e2c993` (fix `d2bd0b0`) | `docs/evidence/kind-oma-file-resources.md` |
| Egress per runtime: an OMA pod cannot reach the LLM stand-in, a multica pod in the same namespace can; config refuses mixing model-egress runtimes with others in a namespace | sandbox-service `main`, `a8200b3` (fixes `81e71c1`, `457807e`) | `docs/evidence/kind-egress-per-runtime.md` |
| OMA delivery head re-proof without the idle-exit code: cancel → idle (sleep gone in 2 s, idle in 8 s, next message works) and file placement at `/data/attachments` with one warning for an unwritable path | `Comet0322/open-managed-agents`, `fix/opensandbox-work-reconnect`, `f93e57e` | `docs/evidence/kind-delivery-head.md` |

The earlier rows for cancel → idle and file resources ran on wip builds (`c755736`, `26567da`); their files now live on the delivery branch as `4a32571` and `e47477c` and name those builds.
| OMA code-review fixes M1–M3, L1–L4: an interrupt during a SIGTERM-ignoring tool (`trap '' TERM; sleep 300` under setsid) leaves nothing running; an agent's edit to a placed file survives the next Work; the session never reads terminated | `Comet0322/open-managed-agents`, `fix/opensandbox-work-reconnect`, `398abe3` | `docs/evidence/kind-review-fixes.md`, review `docs/evidence/code-review.md` |

After any interrupt the next Work emits `acp_semantic_recovery`: the interrupted turn leaves no native checkpoint, so the follow-up continues from OMA's canonical history. Expected.

