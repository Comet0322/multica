# v0.19.2 replay record

Official upstream commit `88c2c27dfcafa429ed3a039a801a4921a18b630f`. The
historical starting point is the original v0.11.0 series in this repository.
The profile pins the patch digest, tree and final commit. Native deletion
starts from the native source tree in the official tag. The responsive Web
routes, API, Helm chart, database migrations and object storage remain in
the profile.

| Original change | v0.19.2 treatment |
| --- | --- |
| `9eba02eaf2` typed names and sqlc | Regenerated with the original typed tool on server and tests. Resolved Weixin ticket and TOTP ciphertext name collisions. The typed gate repeats rename, builds, vets, runs sqlc and checks the generated tree. |
| `1a6c3af37e` deployment defaults | Replayed applicable hunks and required the Compose database password. Upstream already has the required JWT environment input and backend non-root image. Adapted CI fixture inputs, bound performance workflow inputs through the environment and made the e2e fixtures require a configured DSN. Worktree setup uses the shared service password and a private generated JWT signing input. |
| `f61f6052b0` wording | Scanner-only wording excluded by the upgrade procedure. |
| `b2c357f9e9` server filesystem, request and integer hardening | Ported applicable helpers and call sites. Changed or deleted call sites with unresolved historical hunks are listed below. |
| `17071ef123` frontend defaults and fixtures | Carried matching hunks. Auth store and renamed issue fixtures need separate triage. |
| `c167c46727` built-in DSN and JWT signing input | Upstream server already requires DATABASE_URL. Removed remaining command and test fallbacks, made development JWT signing ephemeral, preserved the published weak-input denylist and production boot guard. |
| `7b8bd90c47` dependency floors and npm policy | Restored seven days, exotic-source restriction and no downgrade. Carried Chi, shell-quote, brace-expansion and 27 compatible npm floors. The [per-selector inventory](historical-floors.json) records compatible ranges, superseded or absent resolutions and unresolved parent and peer constraints. The complete regenerated graph goes through the provenance gate. Mermaid and
Vitest required direct catalog changes in addition to overrides. Their reviewed
lock regeneration resolves Mermaid 11.16.1 and Vitest 4.1.12, with the original
compatible range style and the coordinated Vitest package versions. The replay
uses a separate patch so these measured graph changes stay outside the live
automatic repair counts. |
| `47cbec3807` secret fixture spelling | Scanner-only wording excluded by the upgrade procedure. |
| `a203c3973b` scanner wording | Scanner-only wording excluded by the upgrade procedure. |
| `a52dfea49f` Go 1.26.11 | Raised the module floor. Upstream backend image already uses the later Go 1.27 series. |
| `936c1c78a7` Hono and Zod | Restored the Hono floor. The Zod override introduced conflicting peer requirements in shadcn and fumadocs, so the replay retains their original resolution branches for further review. |
| `21ad1d87da` daemon origin and SMTP TLS | Replayed on matching upstream surfaces. |
| `eea40dab43` Helm security context | Preserved upstream backend capabilities drop and seccomp configuration and ported the other applicable templates. |
| `484d382d0b` mobile and Helm scanner wording | Native code is removed by the profile. Scanner-only changes excluded by the upgrade procedure. |
| `62a7b52a44` node-forge | Restored the scoped 1.4.3 floor. |
| `46e12faae4` Helm read-only root | Ported the backend mount layout onto the existing configurable security context and applied the matching frontend/PostgreSQL hunks. |
| `f032c0d376` integer narrowing and bounded headers | Carried matching hunks. New implementations at the paths below need individual equivalence review. |
| `35ad487b7f` project folder test DSNs | Replayed matching hunks. Other DSN defaults in newer tests were removed or replaced with intentionally unreachable local inputs. |
| `738d386698` Weixin and webhook fixtures | Applied matching behavioral hunks. The GitHub handler fixture context diverged. |
| Offline fonts | Reimplemented with the workspace's local Inter, Geist Mono, JetBrains Mono and Source Serif packages. The font stack test still guards locale fallback ordering. |

Additional checks on the changed surfaces ported both local HTTP header
timeouts, capped task sequence narrowing, port and dispatch-limit conversions,
adopted the validated MCP config read, preserved request context for last-used
writes and replies, and restored managed jitter and the test self-executable.
Upstream's identifier parser already checks the int32 bound, the search-index
cursor already has the database parameter type and the wakeup scan uses a
bounded constant. Upstream transcript migration checks regular files and uses an atomic copy. Both GitHub App requests retain the numeric paths and query parameters while building their URL from the configured base. The follow-up also removed native-only brand, radius and
workflow checks, preserving their Web and desktop counterparts.

The supply-chain verification initially rejected `react-redux@9.2.0` and
`reselect@5.1.1`. The profile moves the first path to the mature attested
`react-redux@9.3.1` using the existing peer and dependency ranges.
`recharts@3.8.0` pins `reselect@5.1.1` exactly. The v0.19.2 repair is
authorized to replace the exact catalog pin with Recharts 3.9.0. It is the
first stable 3.x release that declares reselect 5.2.0 exactly and it preserves
the other chart dependency constraints. The transaction also moves the Base UI
and Redux Toolkit edges within their published ranges before running pnpm.
A fresh resolver rejects the stale Base UI edge to reselect 5.1.1 before
deduplication can happen. It checks the complete
resolution and unchanged supply-chain policy, installs frozen, runs a chart
render and the UI suite, and compares advisories before committing both files.

The reviewed dependency batch pins compatible Babel, DOMPurify, Hono,
js-yaml, protobufjs, postcss-selector-parser, React Router, terser and ws
fixes. It coordinates the Electron builder and Squirrel package, takes the
supported parse5 updates through their HAST parents, moves semver only on the
reviewed compatible edges, and upgrades shadcn, Zod and PostHog. React Router's
stable `useTransitions` prop preserves the desktop tab navigation setting.
The separately pinned scan batch bounds integer values, escapes the GitHub
callback page, sets the TLS floor, removes fixed verification defaults and
provisions the chart's application containers with their image user IDs.

The renderer follow-up coordinates Mermaid 12.4.1 with KaTeX 0.18.2.
Markdown and table parsing share the original micromark syntax tokenizer
without its separate HTML renderer dependency. The shared KaTeX renderer runs
after sanitization. Storybook 11.0.2 uses the existing React docgen implementation
without its optional TypeScript docgen peer. Electron Builder and its Squirrel
peer move together to 26.18.1, whose rebuild path uses node-gyp 12 and no longer
pulls the vulnerable glob 10 path.

The scan retains raw diagnostics alongside rendered Helm coverage and records
path-scoped review reasons. Workflow steps bind GitHub expressions through
environment variables, and Docker runtime images check their existing health
endpoints. The remaining Electron builder constraints for tar, minimatch and
semver require supported parent changes before those paths can be upgraded.

The following sections record the **initial** failed hunk paths for traceability.
Some were ported manually or superseded above. They also identify remaining
individual equivalence and historical dependency-floor checks.

### `1a6c3af37e`

- `.github/workflows/ci.yml`
- `.github/workflows/ui-performance.yml`
- `docker-compose.selfhost.yml`
- `e2e/fixtures.ts`
- `e2e/issues.spec.ts`
- `e2e/quick-actions.spec.ts`
- `scripts/init-worktree-env.sh`

### `b2c357f9e9`

- `server/cmd/maintenance/main.go`
- `server/cmd/multica/cmd_repo.go`
- `server/internal/daemon/daemon.go`
- `server/internal/daemon/execenv/codex_skill_strip.go`
- `server/internal/daemon/runtime_mcp.go`
- `server/internal/handler/daemon.go`
- `server/internal/handler/github.go`
- `server/internal/handler/plugin_action.go`
- `server/internal/handler/search_index.go`
- `server/internal/integrations/channel/engine/router.go`
- `server/internal/integrations/ghsnapshot/refresh.go`
- `server/internal/middleware/auth.go`
- `server/internal/middleware/daemon_auth.go`
- `server/internal/service/issue_wakeup.go`
- `server/internal/service/task.go`
- `server/internal/storage/local.go`
- `server/internal/storage/util.go`
- `server/internal/testutil/pi_cleanup_unix.go`
- `server/pkg/agent/codex.go`
- `server/pkg/agent/kimi.go`

### `17071ef123`

- `packages/core/auth/store.ts`
- `packages/views/modals/create-issue-batch-continuation.test.tsx`
- `packages/views/modals/create-issue.test.tsx`

### `c167c46727`

- `server/cmd/migrate/migrate_concurrent_test.go`
- `server/cmd/server/main.go`
- `server/internal/auth/jwt.go`
- `server/internal/auth/jwt_secret_test.go`

### `eea40dab43`

- `deploy/helm/multica/templates/backend.yaml`

### `46e12faae4`

- `deploy/helm/multica/templates/backend.yaml`

### `f032c0d376`

- `server/cmd/multica/cmd_auth.go`
- `server/internal/daemon/health.go`
- `server/internal/handler/connected_apps.go`
- `server/internal/handler/github.go`
- `server/internal/handler/issue_environment.go`

### `738d386698`
