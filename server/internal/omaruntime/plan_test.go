package omaruntime

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

var planConn = Connection{BaseURL: "http://oma.oma.svc:8787/v1", APITicket: "k", EnvironmentID: "env_1", GitGatewayURL: "http://git-gw.internal/mcp", MaxConcurrency: 2}

var planContext = TaskContext{
	IssueTitle: "Login fails", IssueDescription: "Users see a 500 on /login.",
	RequesterID: "user-7", VaultID: "vlt_issue_1", MulticaMCPURL: "http://multica.internal/api/mcp",
}

func issueTask() ClaimedTask {
	return ClaimedTask{
		ID: "task-1", WorkspaceID: "ws-1", IssueID: "issue-1", IssueIdentifier: "MUL-42",
		AuthTicket: "mat_first", Agent: &ClaimedAgent{Instructions: "Write tests first."},
		WorkspaceContext: "Payments team", ProjectTitle: "Checkout", ProjectDescription: "The checkout service.",
	}
}

func TestBuildPlan(t *testing.T) {
	agent := AgentConfig{OMAAgentID: "agent_1"}
	servers := []MCPServer{{"multica", "http://multica.internal/api/mcp"}, {"git", "http://git-gw.internal/mcp"}}
	for _, tc := range []struct {
		name        string
		task        func(*ClaimedTask)
		tc          func(*TaskContext)
		prior       string
		attachments []FileResource
		in, out     []string // prompt must / must not contain
	}{
		{
			name: "issue run",
			in: []string{"Run: task-1\nIssue: MUL-42", "Login fails", "Users see a 500 on /login.", "Agent instructions:\nWrite tests first.",
				"Workspace context:\nPayments team", "Project:\nCheckout\nThe checkout service."},
			out: []string{"follow-up", "Triggering comment", "Attachments:", "mat_"},
		},
		{
			name: "comment follow-up",
			task: func(t *ClaimedTask) {
				t.ID, t.PriorSessionID, t.AuthTicket = "task-2", "sess_earlier", "mat_second"
				t.CoalescedComments = []ClaimedComment{{AuthorName: "Ann", Content: "Also check the logout page."}}
				t.TriggerAuthorName, t.TriggerCommentContent = "Bob", "Please retry with the fix."
			},
			prior: "sess_earlier",
			in: []string{"This is a follow-up on the same issue", "Run: task-2", "Comment by Ann:\nAlso check the logout page.",
				"Triggering comment by Bob:\nPlease retry with the fix."},
			out: []string{"mat_"},
		},
		{
			name: "chat-less issue without comments or project",
			task: func(t *ClaimedTask) {
				t.Agent, t.WorkspaceContext, t.ProjectTitle, t.ProjectDescription = nil, "", "", ""
			},
			in:  []string{"Run: task-1", "Login fails"},
			out: []string{"Agent instructions", "Workspace context", "Project:", "Comment by", "Attachments:"},
		},
		{
			name: "attachments listed",
			tc: func(c *TaskContext) {
				c.Attachments = []UploadedFile{{FileID: "file_a", Filename: "screen shot.png"}, {FileID: "file_b", Filename: "screen shot.png"}, {FileID: "file_c", Filename: "../../etc/passwd"}, {FileID: "file_d"}}
			},
			attachments: []FileResource{
				{"file_a", "/data/attachments/screen shot.png"},
				{"file_b", "/data/attachments/screen shot-2.png"},
				{"file_c", "/data/attachments/.._.._etc_passwd"},
				{"file_d", "/data/attachments/attachment"},
			},
			in: []string{"Attachments:\n- /data/attachments/screen shot.png\n- /data/attachments/screen shot-2.png\n- /data/attachments/.._.._etc_passwd\n- /data/attachments/attachment\n"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task, ctx := issueTask(), planContext
			if tc.task != nil {
				tc.task(&task)
			}
			if tc.tc != nil {
				tc.tc(&ctx)
			}
			plan, err := BuildPlan(task, planConn, agent, ctx)
			if err != nil {
				t.Fatal(err)
			}
			if plan.Agent != "agent_1" || plan.VaultID != "vlt_issue_1" || plan.PriorSession != tc.prior || !reflect.DeepEqual(plan.MCPServers, servers) || !reflect.DeepEqual(plan.Attachments, tc.attachments) {
				t.Fatalf("plan = %+v", plan)
			}
			wantMeta := map[string]string{MetaTaskID: task.ID, MetaWorkspaceID: "ws-1", MetaIssueID: "issue-1", MetaRequesterID: "user-7", MetaFingerprint: plan.Fingerprint}
			if !reflect.DeepEqual(plan.Metadata, wantMeta) || len(plan.Fingerprint) != 64 {
				t.Fatalf("metadata = %v", plan.Metadata)
			}
			for _, s := range tc.in {
				if !strings.Contains(plan.Prompt, s) {
					t.Errorf("prompt lacks %q:\n%s", s, plan.Prompt)
				}
			}
			for _, s := range tc.out {
				if strings.Contains(plan.Prompt, s) {
					t.Errorf("prompt has %q:\n%s", s, plan.Prompt)
				}
			}
			raw, _ := json.Marshal(plan)
			if strings.Contains(string(raw), task.AuthTicket) {
				t.Fatalf("plan carries the task token: %s", raw)
			}
		})
	}
}

func TestFingerprint(t *testing.T) {
	agent := AgentConfig{OMAAgentID: "agent_1"}
	base, err := BuildPlan(issueTask(), planConn, agent, planContext)
	if err != nil {
		t.Fatal(err)
	}
	same := func(name string, task ClaimedTask, conn Connection, agent AgentConfig, ctx TaskContext, want bool) {
		t.Helper()
		plan, err := BuildPlan(task, conn, agent, ctx)
		if err != nil {
			t.Fatal(err)
		}
		if (plan.Fingerprint == base.Fingerprint) != want {
			t.Errorf("%s: fingerprint kept = %v, want %v", name, !want, want)
		}
	}
	followUp := issueTask()
	followUp.ID, followUp.AuthTicket, followUp.PriorSessionID = "task-2", "mat_rotated", "sess_1"
	followUp.TriggerCommentContent = "again"
	same("follow-up with a new task token", followUp, planConn, agent, planContext, true)
	withFiles := planContext
	withFiles.Attachments = []UploadedFile{{FileID: "file_1", Filename: "a.png"}}
	same("new attachments", issueTask(), planConn, agent, withFiles, true)
	otherKey := planConn
	otherKey.APITicket = "rotated"
	same("rotated OMA key", issueTask(), otherKey, agent, planContext, true)

	same("other OMA agent", issueTask(), planConn, AgentConfig{OMAAgentID: "agent_2"}, planContext, false)
	otherVault := planContext
	otherVault.VaultID = "vlt_other"
	same("other vault", issueTask(), planConn, agent, otherVault, false)
	otherEnv := planConn
	otherEnv.EnvironmentID = "env_2"
	same("other environment", issueTask(), otherEnv, agent, planContext, false)
	noGit := planConn
	noGit.GitGatewayURL = ""
	// MCP servers are brought up to date on a continued session, not a reason for a new one.
	same("git MCP removed", issueTask(), noGit, agent, planContext, true)
	otherURL := planContext
	otherURL.MulticaMCPURL = "http://multica.example/api/mcp"
	same("other Multica MCP URL", issueTask(), planConn, agent, otherURL, true)
}

func TestBuildPlanRefusals(t *testing.T) {
	agent := AgentConfig{OMAAgentID: "agent_1"}
	for name, mutate := range map[string]func(*ClaimedTask, *AgentConfig, *TaskContext){
		"chat task that also has an issue": func(t *ClaimedTask, _ *AgentConfig, _ *TaskContext) { t.ChatSessionID = "chat-1" },
		"leader task without an issue":     func(t *ClaimedTask, _ *AgentConfig, _ *TaskContext) { t.IsLeaderTask, t.IssueID = true, "" },
		"autopilot task":                   func(t *ClaimedTask, _ *AgentConfig, _ *TaskContext) { t.IssueID = "" },
		"connected apps": func(t *ClaimedTask, _ *AgentConfig, _ *TaskContext) {
			t.ConnectedApps = []json.RawMessage{[]byte(`{}`)}
		},
		"custom env":  func(t *ClaimedTask, _ *AgentConfig, _ *TaskContext) { t.Agent.CustomEnv = map[string]string{"A": "b"} },
		"custom args": func(t *ClaimedTask, _ *AgentConfig, _ *TaskContext) { t.Agent.CustomArgs = []string{"--x"} },
		"MCP config": func(t *ClaimedTask, _ *AgentConfig, _ *TaskContext) {
			t.Agent.McpConfig = json.RawMessage(`{"mcpServers":{"a":{}}}`)
		},
		"service tier": func(t *ClaimedTask, _ *AgentConfig, _ *TaskContext) { t.Agent.ServiceTier = "fast" },
		"skill by reference": func(t *ClaimedTask, _ *AgentConfig, _ *TaskContext) {
			t.Agent.SkillRefs = []json.RawMessage{[]byte(`{}`)}
		},
		"unknown effort": func(t *ClaimedTask, _ *AgentConfig, _ *TaskContext) {
			t.Agent.Model, t.Agent.ThinkingLevel = "m", "turbo"
		},
		"effort with no model anywhere": func(t *ClaimedTask, _ *AgentConfig, c *TaskContext) {
			t.Agent.ThinkingLevel, c.agentRead = "high", true
		},
		"no OMA agent":    func(_ *ClaimedTask, a *AgentConfig, _ *TaskContext) { a.OMAAgentID = "" },
		"bad MCP URL":     func(_ *ClaimedTask, _ *AgentConfig, c *TaskContext) { c.MulticaMCPURL = "http://u:p@multica/mcp" },
		"file without ID": func(_ *ClaimedTask, _ *AgentConfig, c *TaskContext) { c.Attachments = []UploadedFile{{Filename: "a"}} },
	} {
		task, a, ctx := issueTask(), agent, planContext
		mutate(&task, &a, &ctx)
		if _, err := BuildPlan(task, planConn, a, ctx); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Each refused setting is named in its message, the same one a save shows.
func TestUnsupportedSettingsAreNamed(t *testing.T) {
	for want, s := range map[string]AgentSettings{
		"custom environment variables": {CustomEnv: 1},
		"custom arguments":             {CustomArgs: 2},
		"per-agent MCP configuration":  {MCPConfig: json.RawMessage(`{"a":1}`)},
		"service tier":                 {ServiceTier: "fast"},
	} {
		if err := s.Refusal(); err == nil || !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), "remove") && !strings.Contains(err.Error(), "clear") {
			t.Errorf("%s: refusal = %v", want, err)
		}
	}
	for _, s := range []AgentSettings{{}, {MCPConfig: json.RawMessage(`{}`)}, {MCPConfig: json.RawMessage(`null`)}} {
		if err := s.Refusal(); err != nil {
			t.Errorf("%+v refused: %v", s, err)
		}
	}
}

func TestBuildPlanTakesSkillsAndModel(t *testing.T) {
	agent := AgentConfig{OMAAgentID: "agent_1"}
	ctx := planContext
	ctx.Skills = []SkillRef{{"custom", "skill_1", "v1"}}
	ctx.BaseSkills = []SkillRef{{"anthropic", "pdf", "1"}}
	ctx.AgentModelID = "agent-model"
	build := func(mutate func(*ClaimedTask)) SessionPlan {
		task := issueTask()
		mutate(&task)
		plan, err := BuildPlan(task, planConn, agent, ctx)
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	plain := build(func(*ClaimedTask) {})
	if plain.Model != nil || len(plain.Skills) != 1 || len(plain.BaseSkills) != 1 {
		t.Fatalf("plain plan = %+v", plain)
	}
	if p := build(func(t *ClaimedTask) { t.Agent.Model = "claude-opus" }); p.Model == nil || *p.Model != (ModelOverride{ID: "claude-opus"}) {
		t.Errorf("model = %+v", p.Model)
	}
	if p := build(func(t *ClaimedTask) { t.Agent.Model, t.Agent.ThinkingLevel = "claude-opus", "xhigh" }); *p.Model != (ModelOverride{ID: "claude-opus", Effort: "xhigh"}) {
		t.Errorf("model and effort = %+v", p.Model)
	}
	if p := build(func(t *ClaimedTask) { t.Agent.ThinkingLevel = "low" }); *p.Model != (ModelOverride{ID: "agent-model", Effort: "low"}) {
		t.Errorf("effort alone keeps the OMA agent's model: %+v", p.Model)
	}
	quick := issueTask()
	quick.IssueID, quick.QuickCreatePrompt = "", "make a thing"
	if p, err := BuildPlan(quick, planConn, agent, ctx); err != nil || len(p.Skills) != 0 {
		t.Errorf("quick-create takes skills: %+v, %v", p.Skills, err)
	}

	// A new skill version or another model is a new session, not a follow-up.
	base := plain.Fingerprint
	other := ctx
	other.Skills = []SkillRef{{"custom", "skill_1", "v2"}}
	if p, _ := BuildPlan(issueTask(), planConn, agent, other); p.Fingerprint == base {
		t.Error("a new skill version kept the fingerprint")
	}
	if p := build(func(t *ClaimedTask) { t.Agent.Model = "claude-opus" }); p.Fingerprint == base {
		t.Error("a model override kept the fingerprint")
	}
	other = ctx
	other.BaseSkills = nil
	if p, _ := BuildPlan(issueTask(), planConn, agent, other); p.Fingerprint != base {
		t.Error("the OMA agent's own skills changed the fingerprint")
	}
	other = ctx
	other.Skills = []SkillRef{{"custom", "skill_2", "v1"}, {"custom", "skill_1", "v1"}}
	reordered := ctx
	reordered.Skills = []SkillRef{{"custom", "skill_1", "v1"}, {"custom", "skill_2", "v1"}}
	a, _ := BuildPlan(issueTask(), planConn, agent, other)
	b, _ := BuildPlan(issueTask(), planConn, agent, reordered)
	if a.Fingerprint != b.Fingerprint {
		t.Error("skill order changed the fingerprint")
	}
}

func TestParseAgentConfig(t *testing.T) {
	cfg, err := ParseAgentConfig(json.RawMessage(`{"oma_agent_id":"agent__3EAR"}`))
	if err != nil || cfg.OMAAgentID != "agent__3EAR" {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
	for _, raw := range []string{`{}`, `{"oma_agent_id":" "}`, `{"claude_agent_id":"agent_1"}`, `null`, `[`} {
		if _, err := ParseAgentConfig(json.RawMessage(raw)); err == nil {
			t.Errorf("%s accepted", raw)
		}
	}
}

func TestConnectionValidate(t *testing.T) {
	if err := planConn.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Connection){
		"no key":            func(c *Connection) { c.APITicket = "" },
		"no environment":    func(c *Connection) { c.EnvironmentID = "" },
		"bad base URL":      func(c *Connection) { c.BaseURL = "oma:8787" },
		"bad git gateway":   func(c *Connection) { c.GitGatewayURL = "git-gw" },
		"zero concurrency":  func(c *Connection) { c.MaxConcurrency = 0 },
		"above concurrency": func(c *Connection) { c.MaxConcurrency = MaxConcurrencyLimit + 1 },
	} {
		c := planConn
		mutate(&c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
