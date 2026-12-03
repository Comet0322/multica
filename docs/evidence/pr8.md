# PR8 evidence: chat turns, squad leader turns and quick-create

Branch `oma/pr8-chat`, on PR6 (`d0d9889f4`). Code commit `ac01462ca`. Run 2026-12-04.

The OMA provider now runs three more kinds of task, ported from the Qoder bridge (`server/internal/qoderruntime`), and PR3's 422 refusals for chat and quick-create are gone.

## What was ported, and how it maps to OMA

| Qoder | Here |
|---|---|
| Chat turn, reply = the run's final message | `KindChat`. One OMA session per Multica chat session: the claim's `prior_session_id` feeds the same continue-or-create rules as issues (idle, same agent, environment and fingerprint). One vault per chat (`Multica chat <id>`, metadata `multica_chat_session_id`), bearer replaced each turn. The final agent message is the `/complete` output, which Multica posts as the chat reply. |
| Squad leader: `OUTCOME:`/`REASON:` header, delegation comment, evaluation | `leader.go`, same parser, same write order, same failure texts. With Multica MCP attached the prompt says the leader may use the tools to read, but must not post the comment or record the evaluation itself (the bridge does both). |
| Quick-create: draft JSON, bridge creates the issue | `quickcreate.go`. The session has no MCP servers and no vault; the bridge creates the issue with the task token, `origin_id` = task, assignee = the squad (or the agent), duplicate-title guard for a lost response (`APIError.Code`). |
| Delivery state, task token never persisted | `Delivery` on the journaled `Run` (flags set and persisted before each write); the leader and quick-create plans are in `SessionPlan` (journaled); the token is in `Bridge.tickets`, in memory, dropped on delivery or cancel. |

Left to PR7: attachments of every kind. A chat message's attachments are named in the prompt as unavailable; quick-create with attachments is refused by the plan and by the handler (422, "Open Managed Agents cannot read attachments").

Hooks outside new files, kept small for the PR7 merge: `claim.go` (an embedded `TurnClaim`, `ClaimedAgent.ID`), `plan.go` (`Kind()` replaces the issue-only check; two plan fields; one `shapePlan` call), `prompt.go` (`turnIntro`/`turnSubject`/`turnOutro` calls; the tools and clone notes became functions), `journal.go` (`Run.Delivery`), `client.go` (`APIError.Code`), `bridge.go` (tickets, `plan()`, `deliver()`), `handler/chat.go` and `handler/issue.go` (the refusals).

## Unit tests

Ported from Qoder's leader and quick-create tests, adapted to the journal and to a driven bridge (`turn_test.go` steps the bridge and restarts it on the same journal):

| Test | Shows |
|---|---|
| `TestChatContinuesTheSameOMASessionAcrossTurns` | turn 2 sends one message into `sess_1`; one create, one vault; bearers are turn 2's token; only the task ID changes on the session; turn 1's reply is not reported again |
| `TestChatStartsANewSessionWhenThePriorOneIsGone`, `TestChatFingerprintFollowsTheIssueRules` | same fingerprint rules as issues |
| `TestBuildChatPlan`, `TestChatPromptVariants`, `TestTaskKind`, `TestChatClaimDecodesFromJSON` | plan, audience lines, attachment notice, kind table |
| `TestLeaderDelegatesAndRecordsTheEvaluation` | one comment in the trigger comment's thread, one evaluation, both with the task token, then complete |
| `TestLeaderLostCommentResponseDoesNotRepost` | intent journaled (no `mat_` in the journal) before the POST; a lost response is never answered with a second comment, across restarts |
| `TestLeaderDeliveryOnceAcrossACrashBeforeCompletion` | comment and evaluation sent, completion fails, two restarts: one comment, one evaluation, then complete |
| `TestLeaderRestartBeforeDeliveryFailsWithoutWriting`, `...AfterTheCommentWasSent...` | no token after a restart: the run fails with the notice and writes nothing |
| `TestLeaderDelegationBlockedFailsVisibly` (4 cases), `...EvaluationRateLimit...` (2), `...LostEvaluation...`, `...RejectedEvaluation...`, `...RejectedComment...`, `...NoAction...`, `...WithoutAHeader...`, `...ActionWithoutAComment...`, `TestParseLeaderOutput` | the rest of Qoder's leader behaviours |
| `TestQuickCreateRoutesTheSquadToItsOMALeader` and 9 more | squad assignee, modal selections, draft parsing, lost response then 409 `active_duplicate_issue`, no tools or vault in the session, attachments refused, restart notices |
| `TestAPIErrorKeepsOnlyAShortCodeOf4xxAnswers` | the error keeps a short lowercase code, never the body |
| `TestBuildPlanRefusals` (changed) | chat and leader are no longer refused; chat with an issue, leader without one and an autopilot task are |

Handler tests (`oma_connection_test.go`, replacing `TestOMARefusesQuickCreate`):

| Test | Shows |
|---|---|
| `TestOMAQuickCreateLimits` | no CLI version gate on OMA; attachments 422 with the OMA name |
| `TestOMASquadQuickCreateRoutesToItsLeader` | a squad whose leader is on OMA: 202, the task is the leader's, the context keeps the squad; with an attachment 422 |
| `TestOMAAgentTakesChatMessages` | a chat message to an OMA agent: 201, task queued for the OMA runtime (was 422) |

Mutation checks: dropping the durable comment intent before the POST fails `TestLeaderLostCommentResponseDoesNotRepost`; delivering only while the run is still "completed" fails `TestLeaderEvaluationAfterBlockedCommentSurvivesARateLimit`; reverting the two handler files fails the three handler tests above (422 again).

## Checks

```
$ go build ./...                                                    # exit 0
$ go vet ./internal/omaruntime ./internal/handler ./cmd/server ./internal/mcpserver
$ go vet -tags omaintegration ./internal/omaruntime                 # exit 0
$ go test -race -count=1 ./internal/omaruntime/... ./internal/mcpserver/...
ok  	…/internal/omaruntime	1.652s
ok  	…/internal/mcpserver	1.010s
$ DATABASE_URL=…/multica go test -race -count=1 -run 'TestOMA|TestSupervisorLease|TestQoder|TestSendChat|TestQuickCreate|TestChat|TestManagedDaemon|TestWorkspaceDeletion' ./internal/handler
Go test: 133 passed in 1 packages
$ go test -count=1 -run 'TestOMA|TestMCP' ./cmd/server
Go test: 9 passed in 1 packages
$ (cd scripts/credscan && go run . -dir ../../server ./...)
credscan: 0 findings (286 loaded packages)
```

## Live run, local OMA (Pi harness, LiteBox)

- OMA: `oma-spike/oma` (main-node, `SANDBOX_PROVIDER=litebox`, unchanged checkout) on `127.0.0.1:28853`, its own `postgres:16-alpine` (`pr8-oma-pg`, 28852). A new user, API key (0600 file), Sonnet 5.5 model card (`"probe":{"ok":true}`; the key went from `~/.config/multica-sandbox/anthropic-key` through `jq --rawfile`, never printed), an environment and two Pi agents with `agent_toolset_20260401` and `always_allow`.
- Multica: this branch's server, CLI and migrate built into one directory, `127.0.0.1:28854`, database `multica_live` in `pgvector/pgvector:pg17` (`pr8-multica-pg`, 28851), `MULTICA_PUBLIC_URL=http://127.0.0.1:28854`.
- The workspace was connected with `PUT /api/workspaces/{ws}/open-managed-agents`; Multica agents `pr8-lead` and `pr8-member` are bound to the two OMA agents.
- All state, logs and secrets lived in a 0700 directory in the session scratchpad.

**Two-turn chat.** Turn 1 (`My secret word is tangerine. Reply with just: OK`) answered in 9 s; turn 2 (`What was the secret word I told you?`) in 6 s:

```
user      My secret word is tangerine. Reply with just: OK
assistant OK
user      What was the secret word I told you? Reply with just the word.
assistant tangerine
agent_task_queue: 01a23de7-c7f4-… completed session_DR6EgmCtEirUWLMFYHfXA
                  01a23de7-fc43-… completed session_DR6EgmCtEirUWLMFYHfXA   (same session)
OMA GET /v1/sessions → one session for the chat: idle, vault_ids [vlt_F-vQmrbjQ5NK9tuuNBsUr],
  metadata multica_chat_session_id = the chat, multica_task_id = turn 2's task
OMA GET /v1/vaults  → "Multica chat 01a23de7-…" (one vault for both turns)
```

A third turn asked for the title of `PR8L-1` through the Multica tools; it made one `tool_use`, answered `Squad check: echo from the member` in 6 s, in the same session. So the chat's vault bearer reaches Multica MCP.

**Squad with an OMA leader and an OMA member.** Squad `pr8-squad` (leader `pr8-lead`, member `pr8-member`). Issue PR8L-1, assigned to the squad: "have the member run `echo squad-member-ok` and reply with its output; the leader must delegate":

```
0s  pr8-lead:queued
4s  pr8-lead:running
8s  pr8-lead:completed   pr8-member:running      ← the member was triggered 8 s after creation
16s pr8-lead:completed   pr8-member:completed    pr8-lead:running   (the member's reply wakes the leader)
tasks: pr8-lead completed (is_leader_task) | pr8-member completed | pr8-lead completed (is_leader_task)
comments:
 [agent] [@pr8-member](mention://agent/f8405b24-…) Please run `echo squad-member-ok` in the shell and reply here with its output.
 [agent] Output of `echo squad-member-ok`:  squad-member-ok
activity:
 squad_leader_evaluated {"outcome":"action","reason":"Delegated the echo command to pr8-member, …"}
 status_changed todo → in_review
 squad_leader_evaluated {"outcome":"no_action","reason":"pr8-member returned `squad-member-ok`, so the goal is met. …"}
```

The delegation comment was posted once by the bridge (the leader's own tools were not used for it), the member ran on its own OMA session, and both evaluations were recorded. The leader's second turn also moved the issue to `in_review` through the Multica tools. The Qoder bridge's leader could not change status (no CLI there); whether the protocol intends leaders to is not checked here.

**Quick-create to the OMA leader.** `POST /api/issues/quick-create {"squad_id": …, "prompt": "Add a dark mode toggle to the settings page of the dashboard, high priority"}` → 202, the task went queued, running, completed within three 3-second polls, and the bridge created issue `PR8L-2`: title `Add dark mode toggle to dashboard settings page`, priority `high`, assignee the squad. That new squad issue then started a leader turn of its own (the vault list shows `Multica PR8L-2`); it finished.

**Credentials.** `grep -c mat_` over every OMA session and its events, the vault list, the OMA log and the Multica log: 0 each.

Perf: not a target of this PR; the chat turns took 6 to 9 s.

## Cleanup

Only processes this run started were stopped (recorded: the Multica server pid, OMA's process group), then `pr8-oma-pg` and `pr8-multica-pg` were removed and ports 28851 to 28854 were checked free. Nothing in another worktree was touched.

## Not verified

- A live crash or restart of the bridge during a leader's delivery; it is covered by the journal-replay tests only.
- Claude Code in a sandbox pod, the sandbox service and the git gateway: the live agents were Pi on LiteBox, as in PR6. The chat prompt's repository and git notes (for a chat's project) were not exercised.
- IM channel chats (Slack, Lark, WeCom): only the audience line is ported and unit-tested; the reply-file delivery and notice locale belong to PR7.
- `ChatResumeMessage` (the claim's message variant for resumed sessions) is not used; Qoder does not use it either.
