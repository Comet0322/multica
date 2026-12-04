package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/mcpserver"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var (
	mcpCLIOnce sync.Once
	mcpCLIPath string
	mcpCLIErr  error
)

// mcpCLI builds the multica CLI this server would ship with and points
// /api/mcp at it and at the test server.
func mcpCLI(t *testing.T) string {
	t.Helper()
	mcpCLIOnce.Do(func() {
		dir, err := os.MkdirTemp("", "multica-mcp-cli-")
		if err != nil {
			mcpCLIErr = err
			return
		}
		mcpCLIPath = filepath.Join(dir, "multica")
		out, err := exec.Command("go", "build", "-o", mcpCLIPath, "../multica").CombinedOutput()
		if err != nil {
			mcpCLIErr = errors.New(string(out))
		}
	})
	if mcpCLIErr != nil {
		t.Fatalf("build multica CLI: %v", mcpCLIErr)
	}
	t.Setenv("MULTICA_MCP_CLI", mcpCLIPath)
	t.Setenv("MULTICA_MCP_SERVER_URL", testServer.URL)
	return mcpCLIPath
}

// mcpTaskTicket mints a task token for a fresh task of the fixture agent.
func mcpTaskTicket(t *testing.T) (ticket, taskID string) {
	t.Helper()
	ctx := context.Background()
	var agentID, runtimeID string
	if err := testPool.QueryRow(ctx, `SELECT id::text, runtime_id::text FROM agent WHERE workspace_id = $1 ORDER BY created_at LIMIT 1`, testWorkspaceID).Scan(&agentID, &runtimeID); err != nil {
		t.Fatalf("load fixture agent: %v", err)
	}
	if err := testPool.QueryRow(ctx, `INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority) VALUES ($1, $2, 'running', 0) RETURNING id::text`, agentID, runtimeID).Scan(&taskID); err != nil {
		t.Fatalf("insert task: %v", err)
	}
	ticket, err := auth.GenerateAgentTaskToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testPool.Exec(ctx, `INSERT INTO task_token (token_hash, task_id, agent_id, workspace_id, user_id, expires_at) VALUES ($1, $2, $3, $4, $5, $6)`,
		auth.HashToken(ticket), taskID, agentID, testWorkspaceID, testUserID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("insert task token: %v", err)
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM task_upload_intent WHERE task_id = $1`,
			`DELETE FROM task_token WHERE task_id = $1`,
			`DELETE FROM agent_task_queue WHERE id = $1`,
		} {
			if _, err := testPool.Exec(context.Background(), q, taskID); err != nil {
				t.Logf("cleanup %q: %v", q, err)
			}
		}
	})
	return ticket, taskID
}

type authHeader struct{ value string }

func (b authHeader) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.value)
	return http.DefaultTransport.RoundTrip(r)
}

func mcpConnect(t *testing.T, ticket string) (*mcp.ClientSession, error) {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "mcp-integration-test", Version: "1"}, nil)
	return client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint:   testServer.URL + "/api/mcp",
		HTTPClient: &http.Client{Transport: authHeader{ticket}},
		MaxRetries: -1,
	}, nil)
}

func mcpCall(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}
	var text []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text = append(text, tc.Text)
		}
	}
	return strings.Join(text, "\n"), res.IsError
}

func createFixtureIssue(t *testing.T, workspaceID, title string) string {
	t.Helper()
	resp := authRequest(t, "POST", "/api/issues?workspace_id="+workspaceID, map[string]any{"title": title, "status": "todo"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create issue: %d", resp.StatusCode)
	}
	var issue map[string]any
	readJSON(t, resp, &issue)
	id := issue["id"].(string)
	t.Cleanup(func() {
		// Other tests number their issues from the workspace counter; leave none behind.
		if _, err := testPool.Exec(context.Background(), `DELETE FROM issue WHERE id = $1`, id); err != nil {
			t.Logf("delete issue %s: %v", id, err)
		}
	})
	return id
}

func TestMCPServesTheCLIWithTheTaskTicket(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	cliPath := mcpCLI(t)
	ticket, _ := mcpTaskTicket(t)
	session, err := mcpConnect(t, ticket)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer session.Close()

	t.Run("tools are the CLI's commands plus the intent tools", func(t *testing.T) {
		cmds, err := mcpserver.Runner{CLIPath: cliPath}.Describe(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"attachment_upload", "skill_import_path"}
		for _, tool := range mcpserver.BuildTools(cmds) {
			want = append(want, tool.Name)
		}
		var got []string
		for tool, err := range session.Tools(context.Background(), nil) {
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, tool.Name)
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("tools\n got %v\nwant %v", got, want)
		}
	})

	t.Run("comment and status land on the issue as the agent", func(t *testing.T) {
		issueID := createFixtureIssue(t, testWorkspaceID, "MCP comment target")
		if out, isErr := mcpCall(t, session, "issue_comment_add", map[string]any{"args": []string{issueID}, "content": "posted through Multica MCP"}); isErr {
			t.Fatalf("issue_comment_add: %s", out)
		}
		if out, isErr := mcpCall(t, session, "issue_status", map[string]any{"args": []string{issueID, "in_review"}}); isErr {
			t.Fatalf("issue_status: %s", out)
		}

		resp := authRequest(t, "GET", "/api/issues/"+issueID, nil)
		var issue map[string]any
		readJSON(t, resp, &issue)
		if issue["status"] != "in_review" {
			t.Fatalf("status %v, want in_review", issue["status"])
		}
		resp = authRequest(t, "GET", "/api/issues/"+issueID+"/comments", nil)
		var comments []map[string]any
		readJSON(t, resp, &comments)
		found := false
		for _, c := range comments {
			if c["content"] == "posted through Multica MCP" {
				found = true
				if c["author_type"] != "agent" {
					t.Errorf("comment author_type %v, want agent", c["author_type"])
				}
			}
		}
		if !found {
			t.Fatalf("comment not found in %v", comments)
		}
	})

	t.Run("another workspace's issue is refused as the CLI refuses it", func(t *testing.T) {
		ctx := context.Background()
		var otherWorkspaceID string
		if err := testPool.QueryRow(ctx, `INSERT INTO workspace (name, slug, description) VALUES ('MCP other', 'mcp-other-workspace', '') RETURNING id::text`).Scan(&otherWorkspaceID); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { testPool.Exec(context.Background(), `DELETE FROM workspace WHERE id = $1`, otherWorkspaceID) })
		if _, err := testPool.Exec(ctx, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, otherWorkspaceID, testUserID); err != nil {
			t.Fatal(err)
		}
		otherIssue := createFixtureIssue(t, otherWorkspaceID, "not this task's workspace")

		out, isErr := mcpCall(t, session, "issue_get", map[string]any{"args": []string{otherIssue}})
		if !isErr {
			t.Fatalf("issue_get of another workspace's issue succeeded: %s", out)
		}
		cmd := exec.Command(cliPath, "issue", "get", otherIssue, "--output", "json")
		cmd.Dir = t.TempDir()
		cmd.Env = []string{"HOME=" + cmd.Dir, "MULTICA_SERVER_URL=" + testServer.URL, "MULTICA_TOKEN=" + ticket}
		cliOut, cliErr := cmd.CombinedOutput()
		if cliErr == nil {
			t.Fatalf("CLI read another workspace's issue: %s", cliOut)
		}
		if strings.TrimSpace(out) != strings.TrimSpace(string(cliOut)) {
			t.Fatalf("MCP refusal %q differs from the CLI's %q", out, cliOut)
		}
	})
}

func TestMCPRefusesAnythingButAValidTaskTicket(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	mcpCLI(t)
	for name, presented := range map[string]string{
		"member session":      testTicket,
		"unknown task ticket": "mat_" + strings.Repeat("0", 40),
	} {
		t.Run(name, func(t *testing.T) {
			if s, err := mcpConnect(t, presented); err == nil {
				s.Close()
				t.Fatal("connected")
			}
			req, _ := http.NewRequest("POST", testServer.URL+"/api/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			req.Header.Set("Authorization", "Bearer "+presented)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status %d, want 401", resp.StatusCode)
			}
		})
	}
}

func TestMCPRecordsUploadIntentsOncePerTarget(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}
	mcpCLI(t)
	ticket, taskID := mcpTaskTicket(t)
	session, err := mcpConnect(t, ticket)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer session.Close()
	issueID := createFixtureIssue(t, testWorkspaceID, "MCP upload target")

	upload := map[string]any{"path": "/mnt/session/outputs/report.md", "target": "issue", "target_id": issueID}
	first, isErr := mcpCall(t, session, "attachment_upload", upload)
	if isErr {
		t.Fatalf("attachment_upload: %s", first)
	}
	again, isErr := mcpCall(t, session, "attachment_upload", upload)
	if isErr {
		t.Fatalf("attachment_upload again: %s", again)
	}
	var a, b map[string]any
	if err := json.Unmarshal([]byte(first), &a); err != nil {
		t.Fatalf("decode %s: %v", first, err)
	}
	json.Unmarshal([]byte(again), &b)
	if a["id"] != b["id"] || a["status"] != "recorded" || !strings.Contains(a["note"].(string), "when this turn ends") {
		t.Fatalf("first %v, again %v", a, b)
	}
	if out, isErr := mcpCall(t, session, "attachment_upload", map[string]any{"path": "/mnt/session/outputs/chart.png", "target": "chat_reply"}); isErr {
		t.Fatalf("chat_reply: %s", out)
	}
	if out, isErr := mcpCall(t, session, "skill_import_path", map[string]any{"path": "/mnt/session/outputs/my-skill"}); isErr {
		t.Fatalf("skill_import_path: %s", out)
	}
	// The bridge collects only files directly in the outputs directory, so a
	// path in a subfolder, or the directory itself, is refused when recorded
	// instead of being reported as skipped after the turn.
	for tool, bad := range map[string]map[string]any{
		"attachment_upload": {"path": "/mnt/session/outputs/reports/q3.md", "target": "chat_reply"},
		"skill_import_path": {"path": "/mnt/session/outputs/skills/my-skill.zip"},
	} {
		out, isErr := mcpCall(t, session, tool, bad)
		if !isErr || !strings.Contains(out, "directly in /mnt/session/outputs/") {
			t.Errorf("%s %v: isError=%v, %q; want a refusal that names the directory", tool, bad, isErr, out)
		}
	}
	if out, isErr := mcpCall(t, session, "attachment_upload", map[string]any{"path": "/mnt/session/outputs/", "target": "chat_reply"}); !isErr {
		t.Errorf("the outputs directory itself was recorded: %s", out)
	}
	for _, bad := range []map[string]any{
		{"path": "/etc/passwd", "target": "chat_reply"},
		{"path": "/mnt/session/outputs/../../../etc/passwd", "target": "chat_reply"},
		{"path": "/mnt/session/outputs/x", "target": "issue"},
		{"path": "/mnt/session/outputs/x", "target": "chat_reply", "target_id": issueID},
		{"path": "/mnt/session/outputs/x", "target": "skill"},
		{"path": "/mnt/session/outputs/x", "target": "issue", "target_id": issueID, "extra": 1},
	} {
		if out, isErr := mcpCall(t, session, "attachment_upload", bad); !isErr {
			t.Errorf("%v recorded: %s", bad, out)
		}
	}

	rows, err := db.New(testPool).ListTaskUploadIntents(context.Background(), util.MustParseUUID(taskID))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.TargetType+" "+r.Path+" "+util.UUIDToString(r.TargetID))
	}
	want := []string{
		"issue /mnt/session/outputs/report.md " + issueID,
		"chat_reply /mnt/session/outputs/chart.png ",
		"skill /mnt/session/outputs/my-skill ",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("intents\n got %q\nwant %q", got, want)
	}
}
