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


# Final run

Run 2026-12-04, kind cluster `sandbox-dev`, through Multica (no `--direct`) after the round of fixes (migration 690, no `listChanged`, streamed MCP proxy, file resources at `/data/attachments`, execd from the OpenSandbox security fork, egress per runtime). `OMA_E2E_TASK_CONTEXT_FAKE=0`: scenario e used Multica's real task context API. The model key lives only in the LLM gateway stand-in. No key, token or `mat_` value is in this file.

## Versions (final run)

| Part | Version |
|---|---|
| Multica, `oma/final` | `79e1c4ebe` ran; the branch has since moved to `efe0c9f56`, which only adds two docs files (`run-log.md`, `security-scan.md`) |
| OMA fork, `fix/opensandbox-work-reconnect` | `398abe3` (`398abe3dc780`), built in a separate worktree of the repository (`oma-e2e-state/src/oma`) |
| sandbox-service `main` | `c9914f1` |
| Harness, `oma/e2e-harness` (`scripts/oma-e2e/`) | `f5d1e212a` (scenarios c and h strengthened; `b27a3e387` for `--take-kind` and the egress rule) |
| Sandbox image | `oma-e2e-sandbox:398abe3dc780`, id `sha256:f0651b176816314f17dc8920ba45b2b45df23df4d345b4ecf5f8e80b3adcc44e` (Claude Code over `claude-agent-acp` 0.94.0, procps), loaded into kind |
| Model | `claude-sonnet-5-5` through the LLM gateway; `claude-haiku-4-5` for the override agent |

The cluster's earlier sandbox-service deployment (another checkout, other secrets) was removed first (`up.sh --take-kind`). sandbox-service renders one egress policy per runtime in `sbx-b`: the oma pods reach the host on 8792 only (OMA), and the harness's additive policy now selects only the oma runtime's pods and adds the git gateway for them. No other change was needed for per-runtime egress: the LLM stand-in is on the host and only OMA calls it.

## Result (final run)

| | Result | In one line |
|---|---|---|
| a | PASS | `in_review`, the agent's own MCP comment present, 17 s (repeats: 19 s, 17 s) |
| a1 | PASS | `in_review`, reply comment posted by the bridge, 15 s (also 15 s, 15 s) |
| b | PASS | Follow-up ran in the same OMA session and remembered the word |
| c | **FAIL** (product) | The process dies in 4 to 5 s, but the OMA session never returns to `idle` through Multica; the same check passes with one direct `user.interrupt` |
| d | PASS | No `mat_`, `sk-ant-`, provider key or OMA key in the agent's `env` |
| e | PASS | Git gateway allowed the project's repository and refused the other, with the pod IP (real task context) |
| f | PASS | The LLM gateway saw `x-oma-multica-task-id` of the run |
| g | PASS | Custom skill code word came back, the control did not; the override model ran |
| h | PASS | The agent read the PNG at `/data/attachments`, with no `attachment_download`; its report file landed on the issue |
| i | PASS | Chat turn 2 recalled turn 1, one OMA session |

Perf for a and a1 (the plan's number): **17 s, 19 s, 17 s** (a) and **15 s, 15 s, 15 s** (a1). Baseline 15 s, limit 30 s. Previous run: 42 s and 38 s. The 25 s MCP connect is gone, so the time is the baseline again (a pays 2 to 4 s for its extra MCP tool call: inferred from the difference, not isolated). Wall time from issue creation to the task's `completed`, measured by the harness.

## Evidence per scenario (final run)

Full output: `../oma-e2e-state/logs/final/run-<s>.out`, `perf-repeat.out`.

```
a   PASS  session session_pnyPEDa0VyZeyUbWgsTeS stop=completed in 17s; issue status in_review; agent comments ["e2e-ok-9099"]; comments carrying the token (posted through Multica MCP): 1
a1  PASS  session session_pdHDQ1VjGerIGXaqZUQxI stop=completed in 15s; issue status in_review; agent comments ["e2e-ok-7521"]
b   PASS  follow-up reused session session_FB018i6llVQzbF3KmlRcN, agent: word31265
d   PASS  pod dev-a18db5a7ee: 40 variables; credential-like names: ANTHROPIC_AUTH_TOKEN CLAUDE_CODE_MESSAGING_TOKEN HOSTED_INFERENCE_TOKEN
          absent: mat_ token, sk-ant- key, the provider key's value, the OMA API key's value
e   PASS  allowed_exit=0 denied_exit=128; pod dev-80e02f6d82 ip 10.244.0.139
          gateway allow: {"decision":"allow","src_ip":"10.244.0.139","repo":"company/oma-e2e-allowed.git","service":"git-upload-pack","context_source":"multica task-context"}
          gateway deny:  {"decision":"deny","src_ip":"10.244.0.139","repo":"company/oma-e2e-denied.git","reason":"repository not in the task's project"}
f   PASS  2 LLM requests carried x-oma-multica-task-id=01a23f2a-42ce-7483-995d-2cd3704c4287; none other in the window
g   PASS  skill agent: ZEPHYR-12662, its OMA session skills 2; control: "no skill"; override session agent_model claude-haiku-4-5; its 2 model calls: claude-haiku-4-5
i   PASS  turn 1 15 s OK; turn 2 14 s tangerine13308; 2 chat tasks, 1 OMA session (session_NlPWLBL9Q-y_WbMM_6CQv)
```

### h. PASS, read from `/data/attachments`

```
OMA session resources: [{"type":"file","mount_path":"/data/attachments/e2e-probe.png","file_id":"file_NN8mljqNyCA8alNENTzeJ"}]
pod dev-836c45c833: ls /data/attachments: -rw-r--r-- 1 node node 102 e2e-probe.png
tool calls: Read /data/attachments/e2e-probe.png; python3 ... open('/data/attachments/e2e-probe.png','rb'); od -An -tu1 -j16 -N8 /data/attachments/e2e-probe.png
calls to attachment_download: 0; calls that touch /data/attachments: 3
agent: The image is 40x30 pixels and split into two colours: red on the left half and blue on the right half.
report run: completed in 16s; issue attachments [{"filename":"e2e-report.md","uploader_type":"agent","size_bytes":17}]; content e2e-report-31771
```

Product finding 3 of the earlier run (no `/data`) is fixed. The harness now fails h unless the session's tool calls touch `/data/attachments` and none is `attachment_download`.

### c. FAIL: the cancelled session stays `running`

```
FAIL c: the OMA session did not return to idle (status running)
  sleep 300 (under trap '' TERM) running in pod dev-d4a4aa0475
  cancel task 01a23f2c-8251-7be6-a466-cec08c9b81e9: HTTP 200
  process with 'sleep 300' gone after 4s: yes
  session session_p_TajQzJRNgCCR4pyDcTl status running after 61s more, last stop null
  task status cancelled
  session events: [... "user.interrupt" x21]
```

Direct, the same scenario on the same stack passes (`run-c-direct.out`):

```
PASS c (direct): sent user.interrupt; process gone after 2s; session status idle after 8s more, last stop end_turn; next message: stop=end_turn agent: pong
```

**Product finding 5: Multica's cancel retries interrupt a session whose finalization each interrupt invalidates, so the session never reaches `idle` (Multica `omaruntime` cleanup retry, with OMA `fix/opensandbox-work-reconnect` `398abe3`).**
`CancelSession` posts one `user.interrupt` and waits 3 s for `idle` (`cancelConfirmWait`). OMA needs about 3 s after the process is gone to finalize the turn (`finalize-capture` 0.5 s, `finalize-synchronize` 2.3 s). The wait expires, Multica logs `OMA session cleanup will retry error="waiting for OMA cancellation"` and sends the next interrupt 3 s later, and again. Each new interrupt event changes the turn's revision, so OMA rejects the finalization in flight:

```
03:50:23.977 work-recovery   409 gap      consumed_turn_without_terminal
03:50:23.981 work-finalize   started
03:50:27.003 work-finalize   409 rejected turn_revision        (session_p_TajQzJRNgCCR4pyDcTl)
```

(`../oma-e2e-state/logs/final/c-finalize-rejections.out`; the same pair for `session_J07q2OZs6z5p-ZYVDx_cO` at 03:48:12 and 03:48:15.) The loop does not end: a cancelled task's session was still `running` after 300 s with 97 interrupts (`interrupts=97`), and `multica.log` holds 603 retry warnings. It does not depend on the SIGTERM-ignoring tool: a plain `sleep 300` cancelled through Multica was `running` after 56 s with 19 interrupts. Direct reproduction without Multica: after the tool starts, send `user.interrupt` every 3 s eight times: the session is `running` after every one, and `idle` 10 s after the last (`GAP=3`); one interrupt gives `idle` in 8 s.

Consequence seen: a comment posted on the issue while the loop runs starts a new task (new session), which ran for more than 3 minutes with no agent message (task `01a23f35-4392-7ebb-8a40-402390a9240e` `running`, then `failed` when the harness deleted the sessions). The scenario's last step, "the next comment completes", cannot be reached through Multica, so it was not measured there; direct, it completes.

Two causes, either fix ends the loop: OMA should treat a repeated interrupt of an already interrupted turn as a no-op that does not change the revision a finalization is waiting on (`turn_revision`), or Multica should not re-send an interrupt to a session whose last interrupt it has already accepted (it should poll the status for longer than the finalization takes, 3 s is shorter than the 3.1 s measured). The earlier run's note "last stop null, not shown idle" was this same condition: the harness did not wait for `idle`; the strengthened c does.

## Harness commits (final run)

| Commit | Fix |
|---|---|
| `b27a3e387` | `--take-kind` removes another checkout's sandbox-service first (its Postgres password does not match this checkout's secrets: the new pods crash-looped on password authentication); the git gateway's additive NetworkPolicy selects the oma runtime's pods only |
| `f5d1e212a` | c: `trap '' TERM; sleep 300`, then process gone, session `idle`, next comment (direct: message) completes, session events printed on failure. h: tool calls must touch `/data/attachments` and none may be `attachment_download` |

Not product: the run's `up.sh` first failed on that password mismatch (cluster left by another checkout); fixed in the harness as above.

## Stopped

`down.sh` ran at the end: nothing of the harness keeps running (output in `../oma-e2e-state/logs/final/down.out`).

# Cancel rerun

Run 2026-12-04, kind cluster `sandbox-dev`, through Multica (no `--direct`), after both fixes of the cancel loop. `OMA_E2E_TASK_CONTEXT_FAKE=0`. No key, token or `mat_` value is in this file. Run outputs: `../oma-e2e-state/logs/rerun/` (`run-c-1.out` to `run-c-18.out`, `run-a.out`, `run-b.out`, `run-h.out`, `up.out`).

## Versions (cancel rerun)

| Part | Version |
|---|---|
| Multica, `oma/final` | `8bb0e5b6b` (the bridge interrupts once and lets the session settle for 60 s); server built from this worktree by `up.sh` |
| OMA fork, `fix/opensandbox-work-reconnect` | `a2235aa` (`a2235aab46dd`; a repeated interrupt during settling is a no-op), built in the harness's own worktree (`oma-e2e-state/src/oma`, HEAD checked equal to `a2235aab46ddf06ba902674fc097b6587f60ef96`) |
| sandbox-service `main` | `c9914f1` |
| Harness, `oma/e2e-harness` | `356e4cb7b` (on top of `f5d1e212a`) |
| Sandbox image | `oma-e2e-sandbox:a2235aab46dd`, id `sha256:f0651b176816314f17dc8920ba45b2b45df23df4d345b4ecf5f8e80b3adcc44e` (the same id as `oma-e2e-sandbox:398abe3dc780` of the last run: the image holds the launcher and the work-item CLI, which `a2235aa` leaves as they were) |
| Model | `claude-sonnet-5-5` through the LLM gateway |

`up.sh <this worktree> --take-kind` replaced the other session's sandbox-service deployment (agreed by the task).

## Result (cancel rerun)

| | Result |
|---|---|
| c, 18 attempts | 16 PASS (c3 to c18). c1 FAIL (product, intermittent, below). c2 FAIL (harness, fixed: the next comment re-ran `sleep 300`). Three required runs: c4, c5, c6 PASS |
| a | PASS, 17 s to `in_review`, the agent's MCP comment present |
| b | PASS, the follow-up ran in the same OMA session and remembered the word |
| h | PASS, the PNG read from `/data/attachments` (4 calls, 0 `attachment_download`), the report file attached with its content |

The loop is gone: in 17 of 18 cancels the bridge sent exactly one interrupt, and no work-finalize was rejected with `turn_revision` (the last such line in `oma.log` is from 03:59, before this run). The OMA log of the run holds no `turn_revision` at all.

## c, per run

Per run: seconds until the `sleep 300` process is gone, seconds from the cancel until the session read `idle` (the harness polls every 2 s), `user.interrupt` events in the OMA session (the bridge is their only sender in this scenario), the work-finalize responses of the session in OMA's log until idle, and the next comment on the same issue.

| Run | Result | Process gone | Idle after cancel | Interrupts | Work-finalize | Next comment |
|---|---|---|---|---|---|---|
| c3 | PASS | 4s | 11s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c4 | PASS | 6s | 12s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c5 | PASS | 5s | 13s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c6 | PASS | 6s | 12s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c7 | PASS | 4s | 11s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c8 | PASS | 5s | 11s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c9 | PASS | 2s | 11s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c10 | PASS | 7s | 13s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c11 | PASS | 7s | 13s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c12 | PASS | 2s | 11s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c13 | PASS | 5s | 13s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c14 | PASS | 7s | 13s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c15 | PASS | 6s | 12s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c16 | PASS | 6s | 13s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c17 | PASS | 3s | 11s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |
| c18 | PASS | 2s | 9s | 1 | 1 committed, 0 `turn_revision` | completed, `pong`, same session |

Sample, c4 (`run-c-4.out`):

```
PASS c: interrupt killed a SIGTERM-ignoring tool, the session returned to idle, the next message completed
  cancel task 01a23f52-3600-7e9f-b354-ec490bdd1d4e: HTTP 200
  process with 'sleep 300' gone after 6s: yes
  session session_0sgKqLfx0Mxs6NgPTJxnV status idle after 6s more, last stop end_turn
  idle 12s after the cancel; user.interrupt events in the session: 1
  work-finalize outcomes (OMA log): {"action":"work-finalize","status":200,"result_type":"committed","reason":null}
  task status cancelled
  next comment: task 01a23f52-847e-795d-95f8-48c683b658c6 completed session session_0sgKqLfx0Mxs6NgPTJxnV agent: pong
  same OMA session as the interrupted run
```

Time to idle is 9 to 13 s over the 16 passes (process gone 2 to 7 s), the same as one direct interrupt before the fix (8 s).

### c1. FAIL (product, 1 of 18): the session stayed `running`

The first cancel after `up.sh`. One interrupt, process gone after 2 s, no finalization ever, session `running` for the whole 61 s window and until the harness deleted it:

```
FAIL c: the OMA session did not return to idle (status running)
  cancel task 01a23f4b-6d1b-7aa8-bb17-81f73c278dde: HTTP 200
  process with 'sleep 300' gone after 2s: yes
  session session_haoL5uq1UVxonJl5yE3kv status running after 61s more, last stop null
  idle 63s after the cancel; user.interrupt events in the session: 1
  work-finalize outcomes (OMA log):            (none)
  session events: ["span.model_request_start","session.status_running","session.usage","user.interrupt"]
```

OMA log of that session (`oma.log`, 04:24 UTC): `inputs-read 200` every 0.5 s until the interrupt, then `04:24:08.216 work.inputs.http inputs-read 409`, then no `work-recovery`, no `work-finalize`; only `management.current` polls (88 of them) until the harness's cleanup (`management.kill` 04:25:32). In the 16 passes the sequence after the interrupt is `inputs-read 200`, 3 s later `work-recovery 409 consumed_turn_without_terminal`, then `work-finalize 200 committed`. So the runner killed the process but did not report the turn's end after that one `inputs-read 409`. The cancel came 0.8 s after the model's tool-call response (04:24:06.7) and 8 s after the claim. Not reproduced in 17 further cancels (also on the same kind of fresh pod each time), so the trigger is not known; the pod was gone when this was looked at (the harness deletes the session and the pod goes with it). Whether the bridge's retry after its 60 s window would have settled it was not observed (the harness stops at 61 s). Since this run the harness prints OMA's log and the pod's logs when the session is not idle.

### c2. FAIL (harness, fixed)

The interrupt part passed (`idle 11s`, one `work-finalize 200 committed`), but the next comment's task ran 240 s without completing: the follow-up prompt carries the issue description, which still said "Run exactly this: `trap '' TERM; sleep 300`" (inferred: the LLM gateway saw one request for that task, then nothing for 4 minutes; the pod was cleaned up before it could be checked). The harness now replaces the description before commenting and prints when `sleep 300` runs again; c3 to c18 completed with `pong` in the same session.

## Regression of the bridge change

```
a   PASS  session session_vfYygryj4nLzRa6-LQcZ9 stop=completed in 17s; issue in_review; agent comments ["e2e-ok-12380"]
b   PASS  follow-up reused session session_AUHQ4gnjxOamT49E034z6, agent: word14436
h   PASS  PNG 40x30 read from /data/attachments (4 tool calls touch it, 0 attachment_download); image run 19 s; report run 17 s; attachment e2e-report.md content e2e-report-12584
```

## Harness commit (cancel rerun)

| Commit | Change |
|---|---|
| `356e4cb7b` | c replaces the issue description before the next comment; prints seconds to idle, the `user.interrupt` count and the work-finalize responses; on a session that is not idle it prints OMA's log for it and the pod's logs. Pushed to `oma/e2e-harness` |

## Stopped (cancel rerun)

`down.sh` ran at the end.
