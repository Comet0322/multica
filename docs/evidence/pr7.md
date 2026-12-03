# PR7 evidence: attachments through the bridge

Branch `oma/pr7-attachments`, on PR6 (`d0d9889f4`). Run 2026-12-04.

Files move through the bridge in both directions. The sandbox never holds a Multica credential and never calls OMA Files.

## Data shapes

All in `server/internal/omaruntime/attachments.go` (named at the top of the file), plus one table.

| Shape | Meaning |
|---|---|
| `multicaAttachment` | one attachment as Multica lists it (`id`, `filename`, `content_type`, `size_bytes`, `comment_id`, `download_url`) |
| `UploadedFile` (`plan.go`) | `{FileID, Filename, MountPath}`: an OMA file and where it mounts; `SessionPlan.Attachments` holds them |
| `inboundResult` | what a run is given: `[]UploadedFile` plus the names that could not be carried (`TaskContext.UnavailableAttachments`, listed in the prompt as "not available in this session") |
| `sessionResource` | one resource a session already holds (`GET /v1/sessions/{id}/resources`, paged) |
| `UploadIntent` | one recorded upload as the server stores it: `id`, `path`, `target_type` (`issue`, `comment`, `chat_reply`, `skill`), `target_id`, `settled_at`, `outcome` (`uploaded` or `skipped`), `result_id`, `note` |
| `OutputFile` | one file of the session's collected outputs (`filename`, `size_bytes`, `media_type`) |
| `taskFiles` | what the bridge keeps for a task between steps, in memory only: the uploads made but not yet settled, and attempt counts |
| table `task_upload_intent` (migration 689) | adds `settled_at`, `outcome`, `result_id`, `note`; the first outcome wins |

Server routes, task credential only: `GET /api/daemon/tasks/{id}/upload-intents` and `POST /api/daemon/tasks/{id}/upload-intents/{intent}/settle`.

## Design choices

- **Inbound.** At claim, after the first `BuildPlan`, the issue's attachments and the triggering comment's (`trigger_comment_id` is now on the claim) are read with the task credential, uploaded to OMA Files named `<attachment id>__<name>`, and planned as `file` resources at `/data/attachments/<name>` (a repeated name gets a distinct path). The plan is built again with them. A continued session gets only the files it lacks (`priorMounts` finds them by the name prefix), added with `POST /v1/sessions/{id}/resources` before the follow-up; a replay adds nothing twice.
- **Limits.** 25 MiB per file (OMA's upload default), 20 files and 100 MiB per task. Over-limit, unreadable or refused files are not mounted and are named as unavailable. Qoder's image dimension and encoding rules are not ported: images are mounted as files and the agent reads them itself.
- **Outbound, when the turn completes.** `sendFiles` reads the task's intents, lists `GET /v1/sessions/{id}/outputs`, fetches each recorded file, uploads it with the task credential (`/api/upload-file` with `issue_id` or `comment_id`, or `task_id` for a chat reply; `/api/skills/import` for a skill) and settles the intent. A file in outputs without an intent is never read. An intent without a file is settled as skipped and named in the reply (`withNotes`). A file that is not collected yet is waited for (`outputsGrace`, 10 s); a failing upload is retried up to 5 times, a refused one (4xx) is final.
- **Idempotence.** Settled intents are never read again (the server lists only unsettled ones). An upload made but not settled is remembered in `taskFiles.uploaded`, so a failed settle is retried without a second upload. The credential is never persisted, so after a bridge restart the unsettled intents are settled as "not uploaded, or the upload could not be confirmed" and reported; they are never uploaded twice. This favours "never twice" over "always once".
- **Outputs are flat.** OMA's outputs API has no subdirectories, so a path below `/mnt/session/outputs/` is refused with a note, and `skill_import_path` takes a .zip or .skill archive (at most 16 MiB), not a directory. The MCP tool descriptions and the prompt say so.
- **Upload parts carry a Content-Type** (from the extension, else sniffed). The first live run showed OMA storing a PNG as `application/octet-stream` without it.

## Files

| File | Change |
|---|---|
| `omaruntime/attachments.go`, `attachments_test.go` (new) | both directions, the shapes, 16 tests |
| `omaruntime/bridge.go` | `holdTaskFiles` at claim, `inbound` in `plan`, `sendFiles` in `deliver`, cleanup on cancel |
| `omaruntime/sessions.go` | `attachToSession` on a continued session |
| `omaruntime/plan.go`, `prompt.go`, `claim.go` | `UploadedFile`, unavailable names, the environment note, `trigger_comment_id` |
| `handler/task_upload_intents.go` (+ test), `cmd/server/router.go` | the two routes |
| `migrations/689_task_upload_intent_settled.*`, `pkg/db/queries/task_upload_intent.sql`, `pkg/db/generated/*` | settle columns and queries (only these generated files; `models.go` patched by hand, since sqlc 1.31.1 also reverts the repo's token to ticket renames elsewhere) |
| `mcpserver/intents.go` | tool descriptions: flat outputs, archive-only skills |
| `docs/oma-runtime.md`, `docs/oma-runtime-plan.md` | limits as built, PR7 ticked |

## Checks

```
$ cd server && go build ./... && go vet ./internal/omaruntime/... ./internal/mcpserver/... ./internal/handler/ ./cmd/server/ ./pkg/db/... \
    && go vet -tags omaintegration ./internal/omaruntime/                       # exit 0
$ go test -race -count=1 ./internal/omaruntime/... ./internal/mcpserver/... ./cmd/migrate ./internal/migrations
Go test: 242 passed in 4 packages
$ DATABASE_URL=…/multica_test go test -race -count=1 ./internal/handler/ -run Intent
--- PASS: TestTaskUploadIntentsAreListedAndSettledOnce
ok  	github.com/multica-ai/multica/server/internal/handler
$ DATABASE_URL=…/multica_test go test -count=1 ./cmd/server/
Go test: 883 passed in 1 packages
$ cd scripts/credscan && go run . -dir ../../server ./...
credscan: 0 findings (286 loaded packages)
```

`gofmt -l` lists six files under `internal/auth`, `internal/integrations/lark` and `pkg/featureflag`; none is touched by this branch.

New tests, all with `-race`:

| Test | Shows |
|---|---|
| `TestIssueAndTriggerCommentAttachmentsAreMountedAndTheRestListedAsUnavailable` | issue and trigger-comment files mounted; others named unavailable in the prompt |
| `TestAttachmentsWithTheSameNameGetDistinctMountPaths` | two files named alike mount apart |
| `TestAContinuedSessionGetsOnlyTheAttachmentsItLacks` | new attachment on a continued session: one resource added, the old one not again |
| `TestAddingToAContinuedSessionIsRepeatable` | a replay of that step adds nothing |
| `TestARecordedFileIsUploadedToItsTargetAndSettled` | file with an intent: uploaded to its target, intent settled `uploaded` |
| `TestFilesWithoutAnIntentAreNotUploaded` | file without an intent: never fetched or uploaded |
| `TestTheReplyOfACompletedTaskNamesFilesThatDidNotArrive` | intent without a file: settled skipped, named in the reply |
| `TestAnUploadWhoseSettlementFailedIsNotRepeated` | upload succeeded, settle failed: the retry settles without a second upload |
| `TestSettledIntentsAreNeverReadAgain` | replay after settlement: no fetch, no upload |
| `TestARestartedBridgeCannotUploadAndSaysSo` | crash after the upload: new bridge uploads nothing, reports the intents |
| `TestSkillIntentsImportAnArchiveAndRefuseOtherFiles` | skill target: archive imported, a directory or plain file refused |
| `TestChatReplyUploadsAreTiedToTheTask` | chat reply upload carries `task_id` |
| `TestAFileOverTheSizeLimitIsReportedNotFetched` | size limit, reported without a fetch |
| `TestAFileNotCollectedYetIsWaitedFor` | the grace wait for a late output |
| `TestAnUploadThatKeepsFailingIsSkippedAfterTheAttemptLimit`, `TestARefusedUploadIsFinalNotRetried` | retry bounds |

## Live run, local OMA without kind

- OMA: `oma-spike/oma` `main-node`, `SANDBOX_PROVIDER=litebox`, Pi harness, `127.0.0.1:28812`, its own Postgres container `pr7-oma-db`; user, API key, model card and a Pi agent with `agent_toolset_20260401` and `always_allow` (key read from `~/.config/multica-sandbox/anthropic-key`, never printed).
- Multica: this branch's server, `127.0.0.1:28813`, Postgres container `pr7-multica-pg` (28810), `MULTICA_PUBLIC_URL=http://127.0.0.1:28813`. The workspace is connected to OMA and a Multica agent is bound by `runtime_config.oma_agent_id`.

**(a) An issue with a PNG.** PR7-1 "Describe the attached image", attachment `probe.png` (98 bytes, 37 x 23, red and blue, made for this run). The agent's comment:

```
The image is 37 pixels wide and 23 pixels tall, and it contains two colors: red (#FF0000) and blue (#0000FF).
I read the size from the PNG header and counted the pixels in the decoded data. There are 414 red pixels and 437 blue ones.
$ file probe.png
probe.png: PNG image data, 37 x 23, 8-bit/color RGB, non-interlaced
```

**(b) A report file attached to Multica.** PR7-2 asked the agent to write `/mnt/session/outputs/report.md` and call `attachment_upload` with target `issue`. Server log, the end of the turn (the upload and the settle are the bridge's):

```
06:03:43.413 GET  /api/daemon/tasks/01a23def-28b7-…/upload-intents          200
06:03:43.455 POST /api/upload-file                                           200
06:03:43.459 POST /api/daemon/tasks/01a23def-28b7-…/upload-intents/5f625782-…/settle  200
06:03:43.533 task completed
```

Read back through the API (`GET /api/issues/{id}`, then the download link):

```
report.md  comment_id=null  uploader_type=agent  318 bytes  text/plain; charset=utf-8
# PR7 report

- Attachments keep supporting evidence (logs, screenshots, reports) next to the issue it belongs to.
- They let teammates and agents review the exact artifacts without needing repository or environment access.
- They preserve a durable record of results, making work auditable and easy to revisit later.
```

**(c) A new attachment on a continued session, and a file attached to a comment.** A member comment on PR7-2 carrying a new `codeword.txt` (`launch code: PELICAN-7741`) asked the agent to report the code and attach `answer.txt` to that comment (the agent found the comment's ID with the comment list tool). The task claimed with the prior session and the vault reused (`prior_session=…`, `reused=true`). The agent's reply:

```
The launch code in `codeword.txt` is **PELICAN-7741**. I wrote it to `/mnt/session/outputs/answer.txt` and queued that file for upload to your follow-up comment (01a23df2-b3e3-…).
```

The timeline's comment 01a23df2-b3e3 now carries both files; the agent's file reads back as `PELICAN-7741`:

```
codeword.txt  comment_id=01a23df2-b3e3-…  member  26
answer.txt    comment_id=01a23df2-b3e3-…  agent   13
```

The intents table after both runs, both settled:

```
 path                            | target_type | outcome  | settled | result_id
 /mnt/session/outputs/report.md  | issue       | uploaded | t       | 01a23def-4fce-…
 /mnt/session/outputs/answer.txt | comment     | uploaded | t       | 01a23df2-e1ad-…
```

In OMA, the files created for these runs after the Content-Type fix carry their types (`text/plain; charset=utf-8`, `text/markdown; charset=utf-8`); `probe.png` was uploaded by (a) before the fix and is `application/octet-stream`, and the agent still read it.

## Not verified

- **A crash between the upload and the settle, live.** Covered by unit tests only (`TestAnUploadWhoseSettlementFailedIsNotRepeated`, `TestARestartedBridgeCannotUploadAndSaysSo`).
- **Chat replies and the chat message's attachments, live.** The chat path belongs to PR8; here it is unit-tested only (`TestChatReplyUploadsAreTiedToTheTask`). Replay safety for `chat_reply` rests on the in-memory cache.
- **`skill_import_path` live.** Unit-tested with a fake Multica.
- **A restart between turn end and upload loses the files.** By design (see Idempotence). The intents are reported, not retried.
- **Comment attachments of comments other than the trigger or a coalesced one are not mounted.**
- **Transfers share the bridge step's 30 s.** A large file near the limits on a slow link can fail the step; the retry bound then applies.
- **Not run:** the security-scan SOP and `/code-review`, which `AGENTS.md` asks for at handover, are outside the PR7 bar.
