# PR1 evidence: managed-provider plumbing

Branch `oma/pr1-plumbing`, commit `7789b1396`, on `feat/oma-runtime-v0.11.0` (base `security/v0.11.0`). Run 2026-12-04.

## What was taken

From `origin/feat/claude-managed-agents` (diffed against its merge base with `upstream/main`, `58b5c66a9`), only the managed-daemon plumbing:

- `server/internal/middleware/managed_daemon.go`: a registry of reserved daemon_id prefixes and the provider each may register. It lists `qoder-managed-` → `qoder_cloud` and `oma-managed-` → `open_managed_agents`. `claude-managed-` was not taken.
- `server/internal/middleware/daemon_auth.go`: managed tokens skip the legacy owner lookup by registry, not by the Qoder prefix.
- `server/internal/handler/daemon.go`: `isManagedDaemonID` replaces `isQoderManagedDaemonID`. Registration under a managed token accepts only the provider its prefix reserves. A runtime of any managed provider needs that provider's credential, or a workspace admin.
- `server/internal/handler/qoder_connection.go`: `managedCredentialAllowed` replaces `qoderCredentialAllowed`. The query takes the provider as `$4`.
- `server/internal/handler/qoder_connection_test.go`: one call renamed to `managedCredentialAllowed`. Its assertions are unchanged.
- New `server/internal/handler/managed_daemon_test.go`: the OMA bridge's registration and revocation, end to end through `DaemonAuth`.

These were left out because they belong to a later PR or to Claude: chat and quick-create refusals, agent-config validation by provider, connection-managed runtime refusals, workspace deletion of connections, and the issue-lifecycle query. Each one has a use only once an `open_managed_agents` connection exists (PR3).

## Commands and output

The Postgres for the tests was a throwaway `pgvector/pgvector:pg17` container on `127.0.0.1:28400`, removed afterwards. Handler tests skip without `DATABASE_URL`. The run log has no "Skipping tests" line.

```
$ docker run -d --name pr1-oma-pg -p 127.0.0.1:28400:5432 ... pgvector/pgvector:pg17
$ export DATABASE_URL='postgres://multica:multica@127.0.0.1:28400/multica?sslmode=disable'
$ (cd server && go run ./cmd/migrate up)
  up  684_entitlement_feature_attempt_scope_idx
Done.

$ (cd server && go build ./...)            # exit 0
$ (cd server && go vet ./internal/middleware/ ./internal/handler/)   # exit 0
```

Qoder and OMA tests:

```
$ (cd server && go test ./internal/handler/ -run 'OMA|Qoder|ManagedDaemon|DaemonRPC_Qoder' -count=1 -v)
--- PASS: TestDaemonRPC_QoderClaimRevalidatesConnectionCredential (0.06s)
--- PASS: TestDaemonRegister_RefusesReservedQoderDaemonIDForUsers (0.00s)
--- PASS: TestDaemonRegister_QoderPrefixNeedsLiveConnectionForEveryShape (0.03s)
--- PASS: TestDaemonRegister_OMAManagedDaemonNeedsItsOwnProvidersConnection (0.03s)
--- PASS: TestDaemonRegister_RefusesReservedOMADaemonIDForUsers (0.00s)
--- PASS: TestQoderAgentWritesValidateEffectiveSettings (0.02s)
--- PASS: TestQoderCatalogPaginationAndRedaction (0.00s)
--- PASS: TestQoderCatalogRejectsMalformedAndRedactsErrors (0.00s)
--- PASS: TestQoderOverridesRejectedAtSave (0.00s)
--- PASS: TestQoderConnectionSecrets (0.03s)
--- PASS: TestQoderBaseURL (0.00s)
--- PASS: TestQoderConnectionLimits (0.01s)
--- PASS: TestQoderSaveKeepsPausedConnectionPaused (0.01s)
--- PASS: TestQoderManagedRegistrationAndRevocation (0.01s)
--- PASS: TestQoderRetirementCancelsRemoteAndClearsPrompt (0.03s)
--- PASS: TestQoderStepLeaseReleasesDatabaseConnection (0.01s)
--- PASS: TestQoderSquadQuickCreate (0.02s)
--- PASS: TestQoderQuickCreateLimits (0.00s)
--- PASS: TestQoderQuickCreateSkipsCLIVersionGate (0.00s)
--- PASS: TestQoderDisconnectRemovesConnectionAndUnbindsAgents (0.03s)
--- PASS: TestIssueQoderRepositoryTokenSingleRepositoryScope (0.03s)
--- PASS: TestIssueQoderRepositoryTokenNotCovered (0.01s)
--- PASS: TestIssueQoderRepositoryTokenPermissionRefusal (0.01s)
--- PASS: TestIssueQoderRepositoryTokenRejectsWiderScope (0.01s)
--- PASS: TestQoderIssueLifecycle (0.39s)
ok  	github.com/multica-ai/multica/server/internal/handler	0.811s
```

The new tests fail on the base. The production files were stashed, the test file was kept, and the test was run again:

```
managed_daemon_test.go:80: connected OMA token registering its runtime = 403, want 200
--- FAIL: TestDaemonRegister_OMAManagedDaemonNeedsItsOwnProvidersConnection
managed_daemon_test.go:102: POST /api/daemon/register: expected 403, got 200 ... "daemon_id":"oma-managed-…","owner_id":"1d928328-…"
--- FAIL: TestDaemonRegister_RefusesReservedOMADaemonIDForUsers
```

On the base, a member could own a runtime under `oma-managed-`, and the OMA bridge's token could not register.

The touched packages and every package that imports them, with the race detector:

```
$ (cd server && go test -race -count=1 ./internal/handler/... ./internal/middleware/... ./cmd/server/... \
    ./cmd/multica/... ./ee/projectfolder/... ./internal/daemon/... ./internal/extension/... ./internal/logger/...)
ok  	github.com/multica-ai/multica/server/internal/handler	209.478s
ok  	github.com/multica-ai/multica/server/internal/middleware	1.379s
ok  	github.com/multica-ai/multica/server/cmd/server	19.139s
ok  	github.com/multica-ai/multica/server/cmd/multica	233.537s
ok  	github.com/multica-ai/multica/server/ee/projectfolder	1.241s
ok  	github.com/multica-ai/multica/server/internal/daemon	24.278s
ok  	github.com/multica-ai/multica/server/internal/daemon/execenv	9.365s
ok  	github.com/multica-ai/multica/server/internal/daemon/localenv	24.538s
ok  	github.com/multica-ai/multica/server/internal/daemon/processtree	2.159s
ok  	github.com/multica-ai/multica/server/internal/daemon/repocache	7.729s
ok  	github.com/multica-ai/multica/server/internal/extension	1.278s
ok  	github.com/multica-ai/multica/server/internal/logger	1.020s
```

The importer list came from `go list -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}}' ./...`, filtered on `internal/(handler|middleware)`.

credscan:

```
$ (cd scripts/credscan && go run . -dir ../../server ./...)
credscan: 0 findings (280 loaded packages)
```

Cleanup:

```
$ docker rm -f pr1-oma-pg
$ docker ps -a --filter name=pr1-oma-pg   # none
```

## Not run

- The plan's live box: a local server with an existing Qoder connection that registers and claims against a stub Qoder API. The handler tests cover the same paths in process, through `DaemonAuth`, `DaemonRegister` and the WS claim RPC. No server process was started.
- `make test` (the full Go suite) and `make setup-worktree`. This worktree has no `.env.worktree`, and the shared Postgres belongs to other environments. The throwaway container stood in for it.
