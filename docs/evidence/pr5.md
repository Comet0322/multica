# PR5 evidence: Multica MCP

Branch `oma/pr5-mcp`, 2026-12-04. Goal: an agent whose sandbox holds no credential does everything it did with the `multica` CLI through MCP tools at `/api/mcp`; OMA's MCP proxy attaches the task token outside the sandbox.

## What it serves

- `POST /api/mcp`, Streamable HTTP, stateless, JSON responses (`github.com/modelcontextprotocol/go-sdk` v1.9.0). Only `Authorization: Bearer mat_…` is admitted (`mcpserver.RequireTaskTicket`, then `middleware.Auth`, which binds user, agent, task and workspace). A JWT, a PAT or an unknown `mat_` gets 401.
- Tools come from the CLI the server ships with: the server runs `multica describe-commands` (hidden) once, on the first request, and builds one tool per runnable command. The CLI is found next to the server binary (`/app/multica` in the image), or at `MULTICA_MCP_CLI`. If it is missing, `/api/mcp` answers 503 and the rest of the server runs.
- A call runs that CLI as a subprocess: argv built only from declared flags (`--name=value`), `--output=json` when the command has `--output`, positional arguments after `--`. Its environment is only `MULTICA_TOKEN` (the caller's token), `MULTICA_SERVER_URL` (this server on loopback, or `MULTICA_MCP_SERVER_URL`), the workspace, agent and task IDs `Auth` bound to the token, and a throwaway `HOME`/working directory. Authorization is therefore the CLI's. 2-minute timeout, 1 MiB output cap.
- Never offered: flags that read local input (`--file`, `--attachment`, `--output-dir`, `--*-file`, `--*-stdin`; a test fails when a flag looks like local input and is not named that way), `--output`, the inherited `--server-url`, `--workspace-id`, `--profile`, `--debug`.

| Tool count | 188: 186 generated + `attachment_upload` + `skill_import_path` |
|---|---|
| Runnable CLI commands | 218 |
| Hidden, not served | 3: `describe-commands`, `daemon probe-runtimes`, `issue rerun` (deprecated alias of `rerun-task`) |
| Excluded (29 commands) | `daemon …`, `login`, `setup …`, `config …`, `update`, `auth …`, `version`, `repo checkout` (as planned); `environment …` (talks to the local daemon); `workspace switch`, `runtime profile set-path`, `runtime profile unset-path` (change only the local CLI profile); `agent avatar` (its only input is a local image); `attachment upload` (replaced by the intent tool of the same name) |

Commands that touch the sandbox's files:

| CLI | Tool |
|---|---|
| `attachment download <id>` | `attachment_download`: metadata plus the content inline, up to 1 MiB (image as image content, UTF-8 as text, else a base64 resource); larger is refused. |
| `attachment upload <path>` | `attachment_upload(path, target, target_id)`: records an intent; target `issue` or `comment` (UUID) or `chat_reply`. |
| `skill import --file` | `skill_import_path(path)`: records an intent to import a directory or `.skill`/`.zip` as a new skill. `skill_import` keeps `--url`. |

Paths must be clean and under `/mnt/session/outputs/` (OMA collects outputs from there). Both tools say the upload happens when the turn ends.

## Data shapes

- `cli.CommandDescriptor` (`server/internal/cli/describe.go`): path, usage line, short/long help, hidden, own flags (`FlagDescriptor`: name, pflag type, usage, default, required, hidden, deprecated).
- `mcpserver.Tool` (`server/internal/mcpserver/tools.go`): name (path joined with `_`), descriptor, settable flags, whether it takes positional `args`, whether it has `--output`, JSON schema (`additionalProperties: false`).
- `task_upload_intent` (migration 687; unique index `uq_task_upload_intent_key` on `(task_id, path, target_type, target_id) NULLS NOT DISTINCT` in 688): `id, task_id, workspace_id, issue_id` (the task's, for issue deletion), `path, target_type` (`issue|comment|chat_reply|skill`), `target_id` (set exactly for issue and comment), `created_at`. Recorded with `RecordTaskUploadIntent` (one row per task, path and target; again returns the same row), read with `ListTaskUploadIntents(task_id)`. Swept with the workspace (`DeleteTaskBatch`, `DeleteWorkspaceLeafData`) and the issue (`DeleteIssue`). No uploaded marker yet; PR7 adds what the bridge needs.

## Checks

Postgres: throwaway `pgvector/pgvector:pg17` on `127.0.0.1:28610`, migrated with `go run ./cmd/migrate up` (through 688), removed afterwards.

```
$ cd server && go build ./... && go vet ./internal/mcpserver/ ./internal/cli/ ./cmd/multica/ ./cmd/server/ ./cmd/migrate/ ./internal/handler/
OK

$ go test -count=1 ./internal/mcpserver/ ./internal/cli/ ./cmd/multica/ ./cmd/migrate/ ./internal/migrations/
Go test: 2552 passed in 5 packages

$ go test -count=1 -run 'TestMCPTools' -v ./cmd/multica/
--- PASS: TestMCPToolsAreEveryCommandButTheExclusions   (tools = every visible runnable command, walked independently, minus a literal exclusion list)
--- PASS: TestMCPToolsOfferNoLocalInput                 (no served flag or positional argument looks like local input unless reviewed)

$ go test -count=1 ./internal/mcpserver/ -v
--- PASS: TestArgvKeepsValuesOutOfFlagPosition          ("--content-file=/etc/passwd" as a value or an argument stays a value)
--- PASS: TestArgvRefusesLocalInputAndUnknownFlags      (content-file, content-stdin, attachment, output, server-url, profile; wrong types)
--- PASS: TestSchemaOffersOnlyTheCallerSettableFlags
--- PASS: TestBuildToolsLeavesOutHiddenAndExcludedCommands

$ DATABASE_URL=… go test -count=1 -run TestMCP -v ./cmd/server/      (real CLI binary built by the test, real router)
--- PASS: TestMCPServesTheCLIWithTheTaskTicket
    --- PASS: .../tools_are_the_CLI's_commands_plus_the_intent_tools
    --- PASS: .../comment_and_status_land_on_the_issue_as_the_agent
    --- PASS: .../another_workspace's_issue_is_refused_as_the_CLI_refuses_it   (MCP error text == the CLI's own output for the same token)
--- PASS: TestMCPRefusesAnythingButAValidTaskTicket
    --- PASS: .../member_session          (401)
    --- PASS: .../unknown_task_ticket     (401)
--- PASS: TestMCPRecordsUploadIntentsOncePerTarget   (same call twice → one row; chat_reply and skill recorded; 6 bad inputs refused; ListTaskUploadIntents returns exactly the 3 rows)

$ DATABASE_URL=… go test -count=1 ./cmd/server/ ./internal/handler/
ok  github.com/multica-ai/multica/server/cmd/server
ok  github.com/multica-ai/multica/server/internal/handler   179s   (workspace delete manifest includes task_upload_intent)

$ cd scripts/credscan && go run . -dir ../../server ./...
credscan: 0 findings (283 loaded packages)
```

The coverage test was checked to fail: with `DescribeCommands` cut to two levels, it reported 81 `command … has no tool` errors. An earlier run of the full `cmd/server` suite failed `TestExpireStaleQueuedTasks*` because the MCP tests left issues behind (duplicate issue number); the MCP tests now delete their issues and the suite passes.

## Live run

Server and CLI built from this branch into one directory (`bin/server`, `bin/multica`, so the CLI is found next to the server with no `MULTICA_MCP_CLI`), on `PORT=28611`, `APP_ENV=development`, against database `multica_live` in the same container.

Setup through the API, as a member (dev verification code login) and as a daemon:

```
$ POST /auth/send-code, /auth/verify-code                   → member JWT
$ POST /api/workspaces {"name":"MCP Live","slug":"mcp-live"}
$ POST /api/daemon/register (claude runtime)                → runtime ad104918-…
$ POST /api/agents {"name":"mcp-live-agent","runtime_id":…}
$ POST /api/issues (assigned to the agent)
created MCPL-3 01a23d66-b1e4-77cb-be6f-d5078174c0cd status=todo
$ POST /api/upload-file (a text attachment on the issue)
attachment 01a23d66-b213-7c9c-bdae-574d5e7b4852 notes.txt
$ POST /api/daemon/runtimes/<runtime>/tasks/claim
claimed task 01a23d66-b1ed-72eb-99ab-2e1474e5edd0 issue 01a23d66-b1e4-77cb-be6f-d5078174c0cd status dispatched auth_token mat_…(44 chars)
```

A throwaway Go program (not committed) connected with the SDK's client, `mcp.StreamableClientTransport{Endpoint: "http://127.0.0.1:28611/api/mcp"}` and an `http.Client` whose transport sets `Authorization: Bearer <claimed auth_token>`, listed tools and called them:

```
server: multica
tools/list: 188 tools
   attachment_download  attachment_upload  issue_comment_add  issue_comment_delete  issue_comment_list
   issue_comment_resolve  issue_comment_unresolve  issue_comment_update  issue_status
   repo_add  repo_list  repo_remove  skill_import  skill_import_path          (no daemon_*, login, repo_checkout)

call issue_comment_add {"args":["01a23d66-…"],"content":"Posted by the agent through Multica MCP (PR5 live check)."} -> isError=false
{ "author_type": "agent", "author_id": "bc6ce55b-…", "source_task_id": "01a23d66-b1ed-…", … }
Comment added to issue 01a23d66-b1e4-77cb-be6f-d5078174c0cd.

call issue_status {"args":["01a23d66-…","in_review"]} -> isError=false
{ … "identifier": "MCPL-3", "status": "in_review", … }
Issue MCPL-3 status changed to in_review.

call attachment_download {"args":["01a23d66-b213-7c9c-bdae-574d5e7b4852"]} -> isError=false
{"filename":"notes.txt","id":"01a23d66-b213-7c9c-bdae-574d5e7b4852","size":"41"}
line one of the live attachment
line two

call attachment_upload {"path":"/mnt/session/outputs/report.md","target":"issue","target_id":"01a23d66-…"} -> isError=false
{"id":"31a96d98-5899-4625-88e3-18293864ec3c","note":"Nothing is uploaded now: the file is uploaded when this turn ends, …","path":"/mnt/session/outputs/report.md","status":"recorded","target":"issue","target_id":"01a23d66-…"}
call attachment_upload (same arguments again) -> isError=false
{"id":"31a96d98-5899-4625-88e3-18293864ec3c", …}                         (same row)

call issue_comment_add {"args":["01a23d66-…"],"content-file":"/etc/passwd"} -> isError=true
unknown argument "content-file"

call issue_get {"args":["--content-file=/etc/passwd"]} -> isError=true
resolve issue: issue ref "--content-file=/etc/passwd" is not a recognized issue reference; …
```

Read back as the member, and from the database:

```
$ GET /api/issues/<id> and /api/issues/<id>/comments (member JWT)
MCPL-3 status=in_review
comment author_type=agent author_id=bc6ce55b-… source_task_id=01a23d66-b1ed-72eb-99ab-2e1474e5edd0 'Posted by the agent through Multica MCP (PR5 live check).'

$ psql: select task_id, path, target_type, target_id from task_upload_intent where task_id = '01a23d66-b1ed-…'
 01a23d66-b1ed-72eb-99ab-2e1474e5edd0 | /mnt/session/outputs/report.md | issue | 01a23d66-b1e4-77cb-be6f-d5078174c0cd
(1 row)
```

Server log for those calls: each `POST /api/mcp` is followed by the CLI's own request with the task token, e.g. `POST /api/issues/<id>/comments status=201 … client_platform=cli`, `PUT /api/issues/<id> status=200 … client_platform=cli`, `GET /api/attachments/<id> status=200 … client_platform=cli`.

A token whose task has ended: after `POST /api/daemon/tasks/<earlier task>/start` and `/complete`, its token on `/api/mcp`:

```
{"error":"invalid token"}
 -> HTTP 401
```

Afterwards the server was stopped, the container `pr5-mcp-pg` removed, ports 28610 and 28611 free.

## Not verified here

- OMA's MCP proxy in front of `/api/mcp` (PR6): only the Go SDK client was used.
- `skill_import_path` and the intents being consumed: the bridge upload is PR7.
- `attachment_download` of an image or binary file, and of one over 1 MiB: only a text file was downloaded live.
- The server image: the CLI-next-to-server discovery was exercised from a local build directory, not from `/app` in the Docker image.
