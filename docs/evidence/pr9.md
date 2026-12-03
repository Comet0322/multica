# PR9 evidence: Open Managed Agents in the web and desktop UI

Branch `oma/pr9-ui`, on top of PR1 to PR5. Date 2026-12-04.

## What was built

- Server: `GET /api/workspaces/{id}/open-managed-agents/agents` moved to the member group. Every other connection route stays admin-only, reads included.
- Core: zod parsers, query options and mutations for the connection API (`runtimes/oma*.ts`), `omaAgentId` in the agent draft and `runtime_config.oma_agent_id`, and `isCloudAgentProvider` shared by Qoder and OMA.
- Views: Open Managed Agents row, connect and edit form, detail page (test, pause, resume, disconnect with the plan-change confirmation), agent picker in the create form, an OMA tab in agent settings. Strings in all eight locales.
- Docs: a section in `daemon-runtimes` in six locales, and the brand and acronym rows in the conventions pages.

## Member or admin

Creating or editing a Multica agent is open to members in v0.11.0, so the picker needs the agent list. I moved only that GET to the member group. Settings, check, stop, resume and disconnect stay admin-only. A member sees the OMA runtime in the runtime list and on its page, built from the runtime record, and the UI never reads the admin-only connection for a member. A member who calls it anyway gets 403.

## Checks

| Command | Result |
| --- | --- |
| `pnpm typecheck` | 11 tasks, all green |
| `pnpm lint` | 0 errors. The warnings that remain are in files this branch does not touch |
| `pnpm exec turbo test --filter='!@multica/mobile' --continue` | core 3442, web 413, desktop 1019, docs 358, ee 9 pass. views: 1 failure, see below. ui: 10 failures, see below |
| `pnpm vitest run runtimes agents locales` in `packages/views`, after the last edit | 91 files, 1353 tests, all pass |
| `go build ./...`, `go vet ./cmd/server/` (server) | clean |
| `go test ./cmd/server -run OMA -v`, Postgres `pgvector/pgvector:pg17` migrated with `go run ./cmd/migrate up` | `TestOMAConnectionRoutesRefuseMembers` passes: member `GET .../agents` gets 409 (not connected, so the router let it through), and GET, PUT, check, stop, resume, DELETE get 403 |

Failures that the base also has (measured by stashing this branch and rerunning):

- `common/date-only-picker.test.tsx`, 1 test.
- `packages/ui/components/ui/calendar.test.tsx`, 10 tests.

Both depend on the date. Nothing in this branch touches them.

New tests: `core/runtimes/oma-schema.test.ts`, draft and stored-draft cases, three API client cases, `views/runtimes/components/oma-detail-page.test.tsx` (15: save, check, edit keeps the key, refusal, pause confirm, resume, disconnect plan change, member never reads the connection, unavailable server), `oma-agent-select.test.tsx`, `oma-agent-tab.test.tsx`, six runtimes-page cases, and the Russian plural cases for pause and disconnect. `agent-detail-page.test.tsx` now covers both cloud providers.

## Live run

Setup, all mine, all stopped and removed afterwards:

- Postgres `pgvector/pgvector:pg17` (`pr9-pg`) on 28750, migrated with `go run ./cmd/migrate up`.
- Multica server built from this branch, on 28751, with `JWT_SECRET`, `MULTICA_VCS_SECRET_KEY` and `MULTICA_DEV_VERIFICATION_CODE` set.
- Web app, `next dev --port 28752`, rewriting to the server.
- A local OMA: a throwaway worktree of the spike checkout at fork commit `92c0d27`, `SANDBOX_PROVIDER=litebox`, port 28760, its own `postgres:16-alpine` (`pr9-oma-db`) on 28761. In it: a user, an API key, a Sonnet 5.5 model card (`"probe":{"ok":true}`), an environment, and two agents, `pi-reviewer` and `pi-writer`.
- The model key went from `~/.config/multica-sandbox/anthropic-key` into `jq --rawfile`. The OMA key stayed in a 0600 file and was typed into a password field by Playwright. Neither was printed, and the key field is masked in every screenshot.

`docs/evidence/pr9/capture.mjs` drives Chromium (Playwright) through the whole flow. One run, `--part=all`, produced all 24 screenshots. It exited 0.

| Screenshot | Shows |
| --- | --- |
| `01-runtimes-empty-workspace.png` | Runtimes page of a new workspace |
| `02-add-menu.png` | Add menu lists Open Managed Agents under Cloud services |
| `03-connect-dialog-empty.png` | Connect dialog with the defaults (concurrency 3) |
| `04-check-fails-unreachable.png` | Test connection against an unreachable server shows the error |
| `05-check-fails-environment.png` | Real OMA, wrong environment: `validate OMA environment: OMA API returned HTTP 404` |
| `06-check-passes.png` | Real OMA, right environment: Connection successful |
| `07-runtimes-connected.png` | Connected: the row in the cloud group, starting |
| `08-detail-online.png` | Detail page online, connection facts, key shown as Saved |
| `09-create-agent-form.png` | Create agent with the OMA runtime and the OMA agent field |
| `10-agent-picker-options.png` | The picker lists the agents from OMA |
| `11-agent-picker-chosen.png` | `pi-reviewer` chosen |
| `12-agent-created.png` | Agent created, runs on Open Managed Agents |
| `13-agent-detail.png` | Properties show the OMA agent id |
| `14-agent-settings-oma-tab.png` | Settings tab for the association |
| `15-agent-rebound.png` | Rebound to `pi-writer`, saved |
| `16-detail-with-agent.png` | Runtime page lists the bound agent |
| `17-pause-confirm.png` | Pause confirmation names the agent |
| `18-detail-paused.png` | Paused, Resume offered |
| `19-detail-resumed.png` | Resumed, online again |
| `20-disconnect-confirm.png` | Disconnect confirmation names the agent it unbinds |
| `21-member-runtimes.png` | A member sees the OMA row, online |
| `22-member-detail.png` | A member's page has no connection or manage cards |
| `23-member-agent-picker.png` | A member's picker lists the OMA agents |
| `24-disconnected.png` | After Disconnect: the toast and the empty workspace |

The dev server's error overlay opens on the logged 4xx of the failed checks. The script hides it. It is not part of the product.

API facts from the same server, a workspace owner `ta` and a member `tb`:

```
ta GET open-managed-agents          -> 200 {"configured":true,"status":"online"}
ta GET open-managed-agents/agents   -> 200 {"items":["pi-writer","pi-reviewer"]}
tb GET open-managed-agents          -> 403 insufficient permissions
tb GET open-managed-agents/agents   -> 200 {"items":["pi-writer","pi-reviewer"]}
GET /api/agents                     -> {"name":"OMA reviewer","runtime_config":{"oma_agent_id":"agent_…"}}
```

## Not verified

- A run of an issue on the bound agent. PR3 and PR4 covered the bridge. This PR checked that the UI binds the agent, not that the agent runs.
- The desktop app. It uses the same views, and its typecheck and tests pass, but I did not launch it.
- Chinese, Japanese, Korean, French, Spanish and Russian pages were not looked at in a browser. Locale parity and the Russian plural tests pass.
- Concurrency above 10 and other server validation errors are covered by tests, not by a screenshot.
