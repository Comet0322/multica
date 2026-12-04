package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	agentpkg "github.com/multica-ai/multica/server/pkg/agent"
)

const omaTestKey = "oma-test-key"

// omaTestServer is an OMA that knows one environment and one agent, for the
// key omaTestKey. It returns its base URL with the given host.
func omaTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+omaTestKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/environments/env_ok":
			w.Write([]byte(`{"id":"env_ok"}`))
		case "/v1/models/claude-opus":
			w.Write([]byte(`{"id":"claude-opus"}`))
		case "/v1/agents/agent_ok":
			w.Write([]byte(`{"id":"agent_ok"}`))
		case "/v1/agents":
			w.Write([]byte(`{"data":[{"id":"agent_ok","name":"Pi"}],"next_page":null}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func omaConnectionFixture(t *testing.T) *httptest.Server {
	t.Helper()
	if testHandler == nil {
		t.Skip("database not available")
	}
	withVCSBox(t)
	daemonID := omaDaemonID(testWorkspaceID)
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = testPool.Exec(ctx, `DELETE FROM daemon_token WHERE workspace_id=$1 AND daemon_id=$2`, testWorkspaceID, daemonID)
		_, _ = testPool.Exec(ctx, `DELETE FROM cloud_agent_connection WHERE provider='open_managed_agents' AND workspace_id=$1`, testWorkspaceID)
		_, _ = testPool.Exec(ctx, `DELETE FROM agent WHERE runtime_id IN (SELECT id FROM agent_runtime WHERE workspace_id=$1 AND daemon_id=$2)`, testWorkspaceID, daemonID)
		_, _ = testPool.Exec(ctx, `DELETE FROM agent_runtime WHERE workspace_id=$1 AND daemon_id=$2`, testWorkspaceID, daemonID)
	})
	return omaTestServer(t)
}

func omaBody(baseURL string) map[string]any {
	return map[string]any{"name": "OMA", "base_url": baseURL, "api_key": omaTestKey, "environment_id": "env_ok", "max_concurrency": 2}
}

func saveOMA(t *testing.T, body map[string]any) *testutil.Response {
	t.Helper()
	return testutil.Call(t, testHandler.SaveOMAConnection, vcsHandlerRequest("PUT", "/open-managed-agents", body, ""))
}

func savedOMA(t *testing.T) omaSettings {
	t.Helper()
	cfg, _, _, _, err := testHandler.readOMASettings(context.Background(), testWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// registerOMABridge registers the connection's runtime the way its bridge
// does, with the connection's daemon token, and returns the runtime ID.
func registerOMABridge(t *testing.T, ticket string) (string, int) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"workspace_id": testWorkspaceID, "daemon_id": omaDaemonID(testWorkspaceID),
		"runtimes": []map[string]any{{"type": "open_managed_agents", "runtime_mode": "cloud", "name": "OMA", "status": "online"}},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/daemon/register", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+ticket)
	w := httptest.NewRecorder()
	middleware.DaemonAuth(testHandler.Queries, nil, nil, nil)(http.HandlerFunc(testHandler.DaemonRegister)).ServeHTTP(w, req)
	var resp struct {
		Runtimes []struct {
			ID string `json:"id"`
		} `json:"runtimes"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if len(resp.Runtimes) != 1 {
		return "", w.Code
	}
	return resp.Runtimes[0].ID, w.Code
}

func TestOMAConnectionLifecycle(t *testing.T) {
	oma := omaConnectionFixture(t)
	body := omaBody(oma.URL + "/v1")

	var view omaSettingsView
	saveOMA(t, body).Want(200).JSON(&view)
	if !view.Configured || !view.HasAPIKey || !view.Enabled || view.Status != "starting" || view.BaseURL != oma.URL+"/v1" || view.MaxConcurrency != 2 {
		t.Fatalf("view after connect: %+v", view)
	}
	var encrypted string
	dbfx.QueryRow(t, `SELECT config_encrypted FROM cloud_agent_connection WHERE provider='open_managed_agents' AND workspace_id=$1`, testWorkspaceID).Scan(&encrypted)
	raw, _ := json.Marshal(view)
	if strings.Contains(encrypted, omaTestKey) || strings.Contains(string(raw), omaTestKey) {
		t.Fatal("plaintext OMA key exposed")
	}
	cfg := savedOMA(t)
	var daemonID string
	dbfx.QueryRow(t, `SELECT daemon_id FROM daemon_token WHERE token_hash=$1`, auth.HashToken(cfg.MulticaTicket)).Scan(&daemonID)
	if !strings.HasPrefix(cfg.MulticaTicket, "mdt_") || daemonID != omaDaemonID(testWorkspaceID) {
		t.Fatalf("bridge credential: daemon %q", daemonID)
	}

	body["api_key"] = ""
	saveOMA(t, body).Want(200)
	if savedOMA(t).APITicket != omaTestKey {
		t.Fatal("a blank api_key did not keep the saved key")
	}
	body["environment_id"] = "env_missing"
	saveOMA(t, body).Want(400)
	body["environment_id"] = "env_ok"
	body["multica_token"] = "injected"
	saveOMA(t, body).Want(400)
	delete(body, "multica_token")
	body["base_url"] = "ftp://oma.test/v1"
	saveOMA(t, body).Want(400)
	body["base_url"] = oma.URL + "/v1"

	var ok map[string]bool
	testutil.Call(t, testHandler.CheckOMAConnection, vcsHandlerRequest("POST", "/open-managed-agents/check", body, "")).Want(200).JSON(&ok)
	var agents struct {
		Items []map[string]string `json:"items"`
	}
	testutil.Call(t, testHandler.ListOMAAgents, vcsHandlerRequest("GET", "/open-managed-agents/agents", nil, "")).Want(200).JSON(&agents)
	if len(agents.Items) != 1 || agents.Items[0]["id"] != "agent_ok" || agents.Items[0]["name"] != "Pi" {
		t.Fatalf("agents = %+v", agents.Items)
	}

	testutil.Call(t, testHandler.StopOMAConnection, vcsHandlerRequest("POST", "/open-managed-agents/stop", nil, "")).Want(200).JSON(&view)
	tickets := dbfx.Count(t, `SELECT count(*) FROM daemon_token WHERE workspace_id=$1 AND daemon_id=$2`, testWorkspaceID, omaDaemonID(testWorkspaceID))
	if view.Enabled || view.Status != "stopped" || tickets != 0 {
		t.Fatalf("stop: enabled=%v status=%s tickets=%d", view.Enabled, view.Status, tickets)
	}
	saveOMA(t, body).Want(200).JSON(&view)
	if view.Enabled {
		t.Fatal("saving a stopped connection started it")
	}
	testutil.Call(t, testHandler.ResumeOMAConnection, vcsHandlerRequest("POST", "/open-managed-agents/resume", nil, "")).Want(200).JSON(&view)
	if !view.Enabled || view.Status != "starting" {
		t.Fatalf("resume: %+v", view)
	}

	runtimeID, code := registerOMABridge(t, savedOMA(t).MulticaTicket)
	if code != 200 {
		t.Fatalf("bridge registration = %d", code)
	}
	agentID := dbfx.Agent(t, "OMA agent", runtimeID, testutil.Cols{"runtime_config": testutil.Raw(`'{"oma_agent_id":"agent_ok"}'::jsonb`)})
	taskID := dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "status": "running"})
	saveOMA(t, body).Want(409)
	testutil.Call(t, testHandler.StopOMAConnection, vcsHandlerRequest("POST", "/open-managed-agents/stop", nil, "")).Want(409)
	dbfx.Exec(t, `UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE id=$1`, taskID)

	deleteReq := newRequest("DELETE", "/api/runtimes/"+runtimeID, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("runtimeId", runtimeID)
	deleteReq = deleteReq.WithContext(context.WithValue(deleteReq.Context(), chi.RouteCtxKey, rctx))
	var managed map[string]any
	testutil.Call(t, testHandler.DeleteAgentRuntime, deleteReq).Want(409).JSON(&managed)
	if managed["code"] != "runtime_managed_by_connection" || !strings.Contains(managed["error"].(string), "Open Managed Agents") {
		t.Fatalf("generic delete of the OMA runtime: %v", managed)
	}

	testutil.Call(t, testHandler.DisconnectOMAConnection, vcsHandlerRequest("DELETE", "/open-managed-agents", map[string]any{"expected_active_agent_ids": []string{}}, "")).Want(409)
	disconnect := map[string]any{"expected_active_agent_ids": []string{agentID}}
	testutil.Call(t, testHandler.DisconnectOMAConnection, vcsHandlerRequest("DELETE", "/open-managed-agents", disconnect, "")).Want(200).JSON(&view)
	var bound bool
	dbfx.QueryRow(t, `SELECT runtime_id IS NOT NULL FROM agent WHERE id=$1`, agentID).Scan(&bound)
	if view.Configured || dbfx.Count(t, `SELECT count(*) FROM agent_runtime WHERE id=$1`, runtimeID) != 0 || bound {
		t.Fatalf("disconnect left the connection, runtime or binding: %+v bound=%v", view, bound)
	}
	testutil.Call(t, testHandler.DisconnectOMAConnection, vcsHandlerRequest("DELETE", "/open-managed-agents", disconnect, "")).Want(404)
}

// The unmodified Claude bridge registered a new runtime when its base URL
// changed, and every agent had to be rebound. Here the runtime is keyed by the
// workspace's managed daemon, so it survives any settings change.
func TestOMARuntimeKeepsItsIDWhenTheBaseURLChanges(t *testing.T) {
	oma := omaConnectionFixture(t)
	port := oma.URL[strings.LastIndex(oma.URL, ":"):]
	saveOMA(t, omaBody("http://127.0.0.1"+port+"/v1")).Want(200)
	first := savedOMA(t).MulticaTicket
	runtimeID, code := registerOMABridge(t, first)
	if code != 200 {
		t.Fatalf("first registration = %d", code)
	}
	agentID := dbfx.Agent(t, "OMA bound agent", runtimeID, testutil.Cols{"runtime_config": testutil.Raw(`'{"oma_agent_id":"agent_ok"}'::jsonb`)})

	saveOMA(t, omaBody("http://localhost"+port+"/v1")).Want(200)
	if _, code := registerOMABridge(t, first); code != http.StatusUnauthorized && code != http.StatusForbidden {
		t.Fatalf("the replaced credential registered: %d", code)
	}
	again, code := registerOMABridge(t, savedOMA(t).MulticaTicket)
	if code != 200 || again != runtimeID {
		t.Fatalf("runtime after a base URL change = %s (%d), want %s", again, code, runtimeID)
	}
	var boundTo string
	dbfx.QueryRow(t, `SELECT runtime_id::text FROM agent WHERE id=$1`, agentID).Scan(&boundTo)
	if boundTo != runtimeID {
		t.Fatalf("agent bound to %s, want %s", boundTo, runtimeID)
	}
	var view omaSettingsView
	testutil.Call(t, testHandler.GetOMAConnection, vcsHandlerRequest("GET", "/open-managed-agents", nil, "")).Want(200).JSON(&view)
	if view.RuntimeID != runtimeID || view.BaseURL != "http://localhost"+port+"/v1" {
		t.Fatalf("view = %+v", view)
	}
}

func TestOMAAgentBindingIsValidatedWithOMA(t *testing.T) {
	oma := omaConnectionFixture(t)
	runtimeID := dbfx.Runtime(t, "OMA binding runtime", testutil.Cols{"provider": "open_managed_agents"})
	create := func(name string, extra map[string]any) *testutil.Response {
		dbfx.Cleanup(t, `DELETE FROM agent WHERE workspace_id=$1 AND name=$2`, testWorkspaceID, name)
		body := map[string]any{"name": name, "runtime_id": runtimeID}
		for k, v := range extra {
			body[k] = v
		}
		return testutil.Call(t, testHandler.CreateAgent, newRequest(http.MethodPost, "/api/agents", body))
	}
	if w := create("oma-unconnected", map[string]any{"runtime_config": map[string]any{"oma_agent_id": "agent_ok"}}).Want(400); !strings.Contains(w.Body.String(), "connect Open Managed Agents") {
		t.Fatalf("binding without a connection: %s", w.Body.String())
	}
	saveOMA(t, omaBody(oma.URL+"/v1")).Want(200)

	create("oma-no-binding", nil).Want(400)
	create("oma-unknown-agent", map[string]any{"runtime_config": map[string]any{"oma_agent_id": "agent_missing"}}).Want(400)
	create("oma-unknown-model", map[string]any{"runtime_config": map[string]any{"oma_agent_id": "agent_ok"}, "model": "claude-sonnet"}).Want(400)
	var created struct {
		ID string `json:"id"`
	}
	create("oma-bound", map[string]any{"runtime_config": map[string]any{"oma_agent_id": "agent_ok"}}).Want(http.StatusCreated).JSON(&created)

	update := func(body map[string]any) *testutil.Response {
		return testutil.Call(t, testHandler.UpdateAgent, withURLParam(newRequest(http.MethodPut, "/api/agents/"+created.ID, body), "id", created.ID))
	}
	update(map[string]any{"runtime_config": map[string]any{"oma_agent_id": "agent_missing"}}).Want(400)
	update(map[string]any{"model": "claude-sonnet"}).Want(400)
	update(map[string]any{"description": "still bound"}).Want(200)
}

// What an OMA agent can keep of Multica's agent settings reaches the session
// (skills, model, thinking level); what it cannot is refused where it is
// saved, with a message that names the setting.
func TestOMAAgentOverridesAreMappedOrRefused(t *testing.T) {
	oma := omaConnectionFixture(t)
	saveOMA(t, omaBody(oma.URL+"/v1")).Want(200)
	runtimeID := dbfx.Runtime(t, "OMA overrides runtime", testutil.Cols{"provider": "open_managed_agents"})
	binding := map[string]any{"oma_agent_id": "agent_ok"}
	create := func(name string, extra map[string]any) *testutil.Response {
		dbfx.Cleanup(t, `DELETE FROM agent WHERE workspace_id=$1 AND name=$2`, testWorkspaceID, name)
		body := map[string]any{"name": name, "runtime_id": runtimeID, "runtime_config": binding}
		for k, v := range extra {
			body[k] = v
		}
		return testutil.Call(t, testHandler.CreateAgent, newRequest(http.MethodPost, "/api/agents", body))
	}
	refused := func(w *testutil.Response, setting string) {
		t.Helper()
		w.Want(400)
		if !strings.HasPrefix(w.Body.String(), `{"error":"`+setting) {
			t.Errorf("refusal does not name %q: %s", setting, w.Body.String())
		}
	}

	// Create.
	refused(create("oma-env", map[string]any{"custom_env": map[string]string{"A": "b"}}), "custom environment variables")
	refused(create("oma-args", map[string]any{"custom_args": []string{"--x"}}), "custom arguments")
	refused(create("oma-mcp", map[string]any{"mcp_config": map[string]any{"mcpServers": map[string]any{"a": map[string]any{"url": "http://x"}}}}), "per-agent MCP configuration")
	refused(create("oma-tier", map[string]any{"service_tier": "fast"}), "service tier")
	create("oma-empty-mcp", map[string]any{"mcp_config": map[string]any{}}).Want(http.StatusCreated)
	create("oma-bad-effort", map[string]any{"model": "claude-opus", "thinking_level": "turbo"}).Want(400)
	var created struct {
		ID string `json:"id"`
	}
	create("oma-model-and-effort", map[string]any{"model": "claude-opus", "thinking_level": "high"}).Want(http.StatusCreated).JSON(&created)
	// An effort alone keeps the OMA agent's own model.
	create("oma-effort-only", map[string]any{"thinking_level": "low"}).Want(http.StatusCreated)

	// Update, and the settings the agent already has.
	update := func(body map[string]any) *testutil.Response {
		return testutil.Call(t, testHandler.UpdateAgent, withURLParam(newRequest(http.MethodPut, "/api/agents/"+created.ID, body), "id", created.ID))
	}
	update(map[string]any{"model": "claude-opus", "thinking_level": "xhigh"}).Want(200)
	update(map[string]any{"model": "claude-gone"}).Want(400)
	update(map[string]any{"thinking_level": "turbo"}).Want(400)
	refused(update(map[string]any{"custom_args": []string{"--x"}}), "custom arguments")
	refused(update(map[string]any{"mcp_config": map[string]any{"mcpServers": map[string]any{"a": map[string]any{"url": "http://x"}}}}), "per-agent MCP configuration")
	refused(update(map[string]any{"service_tier": "fast"}), "service tier")

	// Skills are the Multica agent's to have.
	skillID := insertHandlerTestSkill(t, "oma-skill", "Answer BANANA-7.")
	setSkills := testutil.Call(t, testHandler.SetAgentSkills, withURLParam(newRequest(http.MethodPut, "/api/agents/"+created.ID+"/skills", map[string]any{"skill_ids": []string{skillID}}), "id", created.ID))
	setSkills.Want(http.StatusOK)
	addSkill := testutil.Call(t, testHandler.AddAgentSkills, withURLParam(newRequest(http.MethodPost, "/api/agents/"+created.ID+"/skills/add", map[string]any{"skill_ids": []string{skillID}}), "id", created.ID))
	addSkill.Want(http.StatusOK)

	// Environment variables and workspace MCP servers are saved apart from the agent.
	env := testutil.Call(t, testHandler.UpdateAgentEnv, withURLParam(newRequest(http.MethodPut, "/api/agents/"+created.ID+"/env", map[string]any{"custom_env": map[string]string{"A": "b"}}), "id", created.ID))
	refused(env, "custom environment variables")
	serverID := createWorkspaceMcpServerForTest(t, "oma-refused-server", `{"url":"https://linear.example"}`)
	bind := testutil.Call(t, testHandler.AddAgentMcpServer, withURLParam(newRequest(http.MethodPost, "/api/agents/"+created.ID+"/mcp-servers", map[string]any{"server_id": serverID}), "id", created.ID))
	refused(bind, "per-agent MCP configuration")

	// Moving an agent that has a workspace MCP server onto OMA is refused too.
	other := dbfx.Agent(t, "OMA moved agent", testRuntimeID, testutil.Cols{})
	dbfx.Exec(t, `INSERT INTO agent_mcp_server (agent_id, server_id) VALUES ($1, $2)`, other, serverID)
	move := testutil.Call(t, testHandler.UpdateAgent, withURLParam(newRequest(http.MethodPut, "/api/agents/"+other, map[string]any{"runtime_id": runtimeID, "runtime_config": binding}), "id", other))
	refused(move, "per-agent MCP configuration")
}

// Quick-create, squad quick-create and chat reach an agent on OMA: the bridge
// drafts the issue and answers the chat. Only quick-create attachments, which
// the runtime cannot read yet, are refused.
func TestOMAQuickCreateLimits(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	runtimeID := parseUUID(dbfx.Runtime(t, "OMA quick-create limits", testutil.Cols{"provider": "open_managed_agents", "runtime_mode": "cloud", "metadata": `{}`}))
	for _, minimum := range []string{agentpkg.MinQuickCreateCLIVersion, agentpkg.MinQuickCreateFieldsCLIVersion} {
		if status, payload := testHandler.checkQuickCreateDaemonVersionAtLeast(ctx, "test", runtimeID, minimum); status != 0 {
			t.Fatalf("quick-create on OMA needs no CLI version, got %d: %v", status, payload)
		}
	}
	if status, payload := testHandler.checkQuickCreateQoderLimits(ctx, "test", runtimeID, false); status != 0 {
		t.Fatalf("plain quick-create on OMA should be accepted, got %d: %v", status, payload)
	}
	status, payload := testHandler.checkQuickCreateQoderLimits(ctx, "test", runtimeID, true)
	if status != http.StatusUnprocessableEntity || payload["code"] != "agent_unavailable" || payload["reason"] != "Open Managed Agents cannot read attachments; remove them or pick another agent" {
		t.Fatalf("quick-create attachments on OMA = %d %v", status, payload)
	}
	if status, payload := testHandler.checkQuickCreateQoderLimits(ctx, "test", parseUUID(testRuntimeID), true); status != 0 {
		t.Fatalf("a daemon runtime should be accepted, got %d: %v", status, payload)
	}
}

func TestOMASquadQuickCreateRoutesToItsLeader(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID := dbfx.Runtime(t, "OMA squad quick-create", testutil.Cols{"provider": "open_managed_agents", "runtime_mode": "cloud", "metadata": `{}`})
	leaderID := dbfx.Agent(t, "OMA squad leader", runtimeID, testutil.Cols{"runtime_config": `{"oma_agent_id":"agent_1"}`})
	squadID := dbfx.Squad(t, "OMA quick-create squad", leaderID)
	dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE agent_id=$1`, leaderID)

	var response QuickCreateIssueResponse
	testutil.Call(t, testHandler.QuickCreateIssue, newRequest(http.MethodPost, "/api/issues/quick-create", map[string]any{
		"squad_id": squadID, "prompt": "Add a settings page",
	})).Want(http.StatusAccepted).JSON(&response)

	var agentID string
	var raw []byte
	dbfx.QueryRow(t, `SELECT agent_id::text, context FROM agent_task_queue WHERE id=$1`, response.TaskID).Scan(&agentID, &raw)
	var qc service.QuickCreateContext
	if err := json.Unmarshal(raw, &qc); err != nil {
		t.Fatal(err)
	}
	if agentID != leaderID || qc.SquadID != squadID {
		t.Fatalf("quick-create must route to the OMA leader and retain the squad: agent=%s context=%+v", agentID, qc)
	}

	testutil.Call(t, testHandler.QuickCreateIssue, newRequest(http.MethodPost, "/api/issues/quick-create", map[string]any{
		"squad_id": squadID, "prompt": "Read the screenshot", "attachment_ids": []string{"019ec09d-6222-722b-bdfa-427b105d80be"},
	})).Want(http.StatusUnprocessableEntity)
}

func TestOMAAgentTakesChatMessages(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID := dbfx.Runtime(t, "OMA chat runtime", testutil.Cols{"provider": "open_managed_agents", "runtime_mode": "cloud", "metadata": `{}`})
	agentID := dbfx.Agent(t, "OMA chat agent", runtimeID, testutil.Cols{"runtime_config": `{"oma_agent_id":"agent_1"}`})
	sessionID := createHandlerTestChatSession(t, agentID)
	dbfx.Cleanup(t, `DELETE FROM agent_task_queue WHERE agent_id=$1`, agentID)

	req := newRequest(http.MethodPost, "/api/chat-sessions/"+sessionID+"/messages", map[string]any{"content": "hello"})
	req = withChatTestWorkspaceCtx(t, withURLParam(req, "sessionId", sessionID))
	w := httptest.NewRecorder()
	testHandler.SendChatMessage(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("SendChatMessage on an OMA agent = %d: %s", w.Code, w.Body.String())
	}
	var runtime string
	dbfx.QueryRow(t, `SELECT runtime_id::text FROM agent_task_queue WHERE agent_id=$1 AND chat_session_id=$2`, agentID, sessionID).Scan(&runtime)
	if runtime != runtimeID {
		t.Fatalf("the chat task was queued for runtime %q, want the OMA runtime %q", runtime, runtimeID)
	}
}

// The saved key goes only to the saved base URL. A request that names another
// base URL has to bring its own key, or an admin could point the server at a
// host of their own and read the key off the Authorization header.
func TestOMASavedKeyNeverLeavesForAnotherBaseURL(t *testing.T) {
	oma := omaConnectionFixture(t)
	saveOMA(t, omaBody(oma.URL+"/v1")).Want(200)

	var seen int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen++
		w.Write([]byte(`{"id":"env_ok"}`))
	}))
	t.Cleanup(other.Close)

	body := omaBody(other.URL + "/v1")
	body["api_key"] = ""
	testutil.Call(t, testHandler.CheckOMAConnection, vcsHandlerRequest("POST", "/open-managed-agents/check", body, "")).Want(400)
	saveOMA(t, body).Want(400)
	if seen != 0 {
		t.Fatalf("the other host received %d requests with the saved key", seen)
	}
	if got := savedOMA(t); got.BaseURL != oma.URL+"/v1" || got.APITicket != omaTestKey {
		t.Fatalf("a refused save changed the connection: %q", got.BaseURL)
	}

	// The same base URL, written with a trailing slash, still keeps the key.
	body["base_url"] = oma.URL + "/v1/"
	saveOMA(t, body).Want(200)
}
