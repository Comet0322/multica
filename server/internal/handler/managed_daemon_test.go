package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// An Open Managed Agents bridge registers its managed daemon the way the
// Qoder bridge does: only with the live connection of its own provider, only
// its own provider's runtime, and only until the connection is revoked.
func TestDaemonRegister_OMAManagedDaemonNeedsItsOwnProvidersConnection(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	daemonID := "oma-managed-" + testWorkspaceID
	raw, err := auth.GenerateDaemonToken()
	if err != nil {
		t.Fatal(err)
	}
	token, err := testHandler.Queries.CreateDaemonToken(ctx, db.CreateDaemonTokenParams{
		TicketHash: auth.HashToken(raw), WorkspaceID: parseUUID(testWorkspaceID), DaemonID: daemonID,
		ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		testPool.Exec(bg, `DELETE FROM cloud_agent_connection WHERE workspace_id = $1 AND token_id = $2`, testWorkspaceID, token.ID)
		testPool.Exec(bg, `DELETE FROM agent_runtime WHERE workspace_id = $1 AND daemon_id = $2`, testWorkspaceID, daemonID)
		testPool.Exec(bg, `DELETE FROM daemon_token WHERE id = $1`, token.ID)
	})
	asBridge := func(h http.HandlerFunc, body map[string]any) int {
		req := httptest.NewRequest(http.MethodPost, "/api/daemon", strings.NewReader(mustJSON(t, body)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+raw)
		w := httptest.NewRecorder()
		middleware.DaemonAuth(testHandler.Queries, nil, nil, nil)(h).ServeHTTP(w, req)
		return w.Code
	}
	register := func(runtimeType string) int {
		return asBridge(testHandler.DaemonRegister, map[string]any{
			"workspace_id": testWorkspaceID, "daemon_id": daemonID,
			"runtimes": []map[string]any{{"type": runtimeType, "runtime_mode": "cloud", "name": "OMA", "status": "online"}},
		})
	}
	connect := func(provider string) {
		dbfx.Exec(t, `INSERT INTO cloud_agent_connection (workspace_id, provider, owner_id, token_id, config_encrypted, enabled)
			VALUES ($1, $2, $3, $4, 'test-only', true)`, testWorkspaceID, provider, testUserID, token.ID)
	}

	if code := register("open_managed_agents"); code != http.StatusForbidden {
		t.Fatalf("register without a connection = %d, want 403", code)
	}
	// The token belongs to a connection, but of another provider.
	connect("qoder_cloud")
	if code := register("open_managed_agents"); code != http.StatusForbidden {
		t.Fatalf("register with a qoder_cloud connection = %d, want 403", code)
	}
	dbfx.Exec(t, `DELETE FROM cloud_agent_connection WHERE workspace_id = $1 AND token_id = $2`, testWorkspaceID, token.ID)

	connect("open_managed_agents")
	for _, other := range []string{"qoder_cloud", "claude"} {
		if code := register(other); code != http.StatusForbidden {
			t.Errorf("connected OMA token registering a %s runtime = %d, want 403", other, code)
		}
	}
	if code := register("open_managed_agents"); code != http.StatusOK {
		t.Fatalf("connected OMA token registering its runtime = %d, want 200", code)
	}
	var runtimeID, provider string
	dbfx.QueryRow(t, `SELECT id, provider FROM agent_runtime WHERE workspace_id = $1 AND daemon_id = $2`, testWorkspaceID, daemonID).Scan(&runtimeID, &provider)
	if provider != "open_managed_agents" {
		t.Fatalf("registered runtime provider = %q, want open_managed_agents", provider)
	}
	if code := asBridge(testHandler.DaemonHeartbeat, map[string]any{"runtime_id": runtimeID}); code != http.StatusOK {
		t.Fatalf("heartbeat with a live connection = %d, want 200", code)
	}

	dbfx.Exec(t, `UPDATE cloud_agent_connection SET enabled = false WHERE workspace_id = $1 AND provider = 'open_managed_agents'`, testWorkspaceID)
	if code := asBridge(testHandler.DaemonHeartbeat, map[string]any{"runtime_id": runtimeID}); code != http.StatusForbidden {
		t.Fatalf("heartbeat after the connection was disabled = %d, want 403", code)
	}
}

func TestDaemonRegister_RefusesReservedOMADaemonIDForUsers(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	daemonID := "oma-managed-" + testWorkspaceID
	testutil.Call(t, testHandler.DaemonRegister, registerAs(testUserID, daemonID)).Want(http.StatusForbidden)
	var n int
	dbfx.QueryRow(t, `SELECT count(*) FROM agent_runtime WHERE workspace_id = $1 AND daemon_id = $2`, testWorkspaceID, daemonID).Scan(&n)
	if n != 0 {
		t.Fatalf("%d runtimes registered under the reserved OMA daemon_id", n)
	}
}
