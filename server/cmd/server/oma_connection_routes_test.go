package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// Every Open Managed Agents connection route, reads included, is for workspace
// owners and admins only.
func TestOMAConnectionRoutesRefuseMembers(t *testing.T) {
	ctx := context.Background()
	const slug = "integration-tests-oma-member"
	_, _ = testPool.Exec(ctx, `DELETE FROM workspace WHERE slug = $1`, slug)
	var wsID string
	if err := testPool.QueryRow(ctx, `INSERT INTO workspace (name, slug, description) VALUES ('OMA member', $1, '') RETURNING id`, slug).Scan(&wsID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = testPool.Exec(context.Background(), `DELETE FROM workspace WHERE id = $1`, wsID) })
	if _, err := testPool.Exec(ctx, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, wsID, testUserID); err != nil {
		t.Fatal(err)
	}
	base := "/api/workspaces/" + wsID + "/open-managed-agents"
	for _, route := range []struct{ method, path, body string }{
		{"GET", base, ""},
		{"PUT", base, `{"base_url":"http://oma.test/v1","api_key":"k","environment_id":"env_1"}`},
		{"POST", base + "/check", `{"base_url":"http://oma.test/v1","api_key":"k","environment_id":"env_1"}`},
		{"GET", base + "/agents", ""},
		{"POST", base + "/stop", ""},
		{"POST", base + "/resume", ""},
		{"DELETE", base, `{}`},
	} {
		req, err := http.NewRequest(route.method, testServer.URL+route.path, strings.NewReader(route.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+testTicket)
		req.Header.Set("X-Workspace-ID", wsID)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s as a member = %d, want 403", route.method, route.path, resp.StatusCode)
		}
	}
	var n int
	_ = testPool.QueryRow(ctx, `SELECT count(*) FROM cloud_agent_connection WHERE workspace_id = $1`, wsID).Scan(&n)
	if n != 0 {
		t.Fatalf("a member's request created %d connections", n)
	}
}
