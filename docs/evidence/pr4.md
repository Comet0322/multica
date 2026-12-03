# PR4 evidence: task context API

Branch `oma/pr4-task-context`, 2026-12-04. Goal: an external service (git gateway, Multica MCP) learns what one running task may touch, with no credential beyond the task's own token or a service key that opens only this endpoint.

## What it answers

`GET /api/task-context`, one shape for both callers:

| Caller | Request | Answers for |
|---|---|---|
| Task token (`mat_…`) | no parameter, or `?task_id=` equal to its own task | its own task |
| Service key (its lowercase hex SHA-256 listed, comma-separated, in `MULTICA_TASK_CONTEXT_SERVICE_KEYS`; compared in constant time) | `?task_id=<uuid>` | any task |

Only a `dispatched` or `running` task has a context; any other task is 404. A task token is deleted when its task ends, so it gets 401 from Auth before that.

Field sources in v0.11.0:

- `requester`: the task's `accountable_user_id` (equals `originator_user_id` when that is set; the autopilot rule owner otherwise). Null when the task has no attributed human.
- `issue.identifier`: workspace issue prefix plus issue number.
- `project`: the issue's project; for a chat task, the chat session's project under the same visibility rule the chat claim uses.
- `repositories`: the project's `github_repo` resources only (`local_directory` is skipped), never the workspace repos a daemon claim falls back to. `host` is parsed from the URL (scheme URLs and scp-like `git@host:path`). `default_branch` is the resource's `default_branch_hint`, null when not given; v0.11.0 stores no other default branch.

## Checks

Postgres: throwaway `pgvector/pgvector:pg17` on `127.0.0.1:28500`, migrated with `go run ./cmd/migrate up`, removed afterwards.

```
$ cd server && go build ./... && go vet ./internal/handler/ ./cmd/server/
OK

$ DATABASE_URL=… go test ./internal/handler/ -run 'TestTaskContext|TestParseTaskContext' -count=1 -v
--- PASS: TestTaskContextFullContextIsTheSameForTaskTokenAndServiceKey
    --- PASS: .../task_token
    --- PASS: .../task_token_naming_its_own_task
    --- PASS: .../service_key
--- PASS: TestTaskContextWithoutProjectOrRepositories
    --- PASS: .../issue_without_project
    --- PASS: .../project_without_repositories
--- PASS: TestTaskContextChatTask                       (chat session, its project and repositories)
--- PASS: TestTaskContextRefusals
    --- PASS: .../token_of_a_finished_task                 (401)
    --- PASS: .../personal_access_token                    (403)
    --- PASS: .../login_session                            (403)
    --- PASS: .../task_token_naming_another_task           (403)
    --- PASS: .../task_token_bound_to_another_workspace    (404)
    --- PASS: .../service_key_without_task_id              (400)
    --- PASS: .../service_key_with_an_unknown_task         (404)
    --- PASS: .../service_key_with_a_finished_task         (404)
    --- PASS: .../unconfigured_key                         (401)
    --- PASS: .../service_key_on_another_route             (401)
--- PASS: TestParseTaskContextServiceKeysAcceptsOnlyLowercaseSHA256Hex
ok  	github.com/multica-ai/multica/server/internal/handler	0.598s

$ DATABASE_URL=… go test ./internal/handler/ ./cmd/server/ ./internal/middleware/ -count=1
ok  	github.com/multica-ai/multica/server/internal/handler	180.335s
ok  	github.com/multica-ai/multica/server/cmd/server	18.011s
ok  	github.com/multica-ai/multica/server/internal/middleware	0.314s

$ cd scripts/credscan && go run . -dir ../../server ./...
credscan: 0 findings (280 loaded packages)
```

## Live

Server built from this branch, run on `:28501` against the same Postgres (database `multica_live`, dropped afterwards), with `MULTICA_DEV_VERIFICATION_CODE`, a fresh `JWT_SECRET` and one service key hash in `MULTICA_TASK_CONTEXT_SERVICE_KEYS`. Login through `/auth/send-code` and `/auth/verify-code`. The task token comes from a real claim, `POST /api/daemon/runtimes/{runtimeId}/tasks/claim`, as the daemon makes it, followed by `POST /api/daemon/tasks/{id}/start`. Script: create workspace (prefix `OMAS`), register a daemon runtime, create agent, project, `github_repo` resource, and an issue in the project assigned to the agent; claim; curl.

```
$ claim the task as the daemon does: POST /api/daemon/runtimes/a2605a73-…/tasks/claim
task 01a23d60-49a1-7ed7-8a29-dfe2ba9ee28d, auth_token mat_… (44 chars)
start HTTP 200

$ curl -H 'Authorization: Bearer mat_…' http://127.0.0.1:28501/api/task-context
HTTP 200
{
  "task": {"id": "01a23d60-49a1-7ed7-8a29-dfe2ba9ee28d", "status": "running"},
  "workspace": {"id": "f5566067-040a-4357-b9e2-b465db2ce143"},
  "requester": {"id": "693270fd-4386-4501-a344-57355966f736", "name": "requester", "email": "requester@example.test"},
  "issue": {"id": "01a23d60-4988-713d-8382-db92e3e22b84", "identifier": "OMAS-1", "title": "Wire the git gateway"},
  "chat_session": null,
  "project": {"id": "e9dd0119-98f9-4217-9c52-529bab61d3b5", "name": "Gateway rollout"},
  "repositories": [
    {"url": "https://gitlab.example/group/repo.git", "host": "gitlab.example", "default_branch": "main"}
  ]
}

$ curl -H 'Authorization: Bearer <service key>' 'http://127.0.0.1:28501/api/task-context?task_id=01a23d60-49a1-7ed7-8a29-dfe2ba9ee28d'
HTTP 200
(same body)

$ both bodies identical?
identical

$ refusals while the task is live
PAT:                                 403
JWT session:                         403
task token, task_id of another task: 403
service key, unknown task_id:        404
service key on GET /api/me:          401
service key on GET /api/issues:      401

$ finish the task as the daemon does: POST /api/daemon/tasks/{id}/complete
complete HTTP 200
task token after completion:         401
service key after completion:        404
```

Server stopped, live database dropped, Postgres container removed.

## Not verified here

- The real git gateway and Multica MCP as callers; the harness stand-in is written against this shape separately.
- A chat task live; the chat path (session project and its repositories) is covered by `TestTaskContextChatTask` only.
