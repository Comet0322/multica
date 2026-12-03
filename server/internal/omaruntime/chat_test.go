package omaruntime

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func chatTask(id, session, message, prior string) ClaimedTask {
	t := bridgeTask(id, `{"oma_agent_id":"agent_1"}`)
	t.IssueID, t.IssueIdentifier = "", ""
	t.ChatSessionID, t.PriorSessionID = session, prior
	t.ChatMessage = message
	return t
}

func TestTaskKind(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*ClaimedTask)
		want   TaskKind
	}{
		{"issue", func(*ClaimedTask) {}, KindIssue},
		{"squad leader", func(t *ClaimedTask) { t.IsLeaderTask = true }, KindLeader},
		{"chat", func(t *ClaimedTask) { t.IssueID, t.ChatSessionID = "", "chat-1" }, KindChat},
		{"quick-create", func(t *ClaimedTask) { t.IssueID, t.QuickCreatePrompt = "", "add a page" }, KindQuickCreate},
		{"chat and issue", func(t *ClaimedTask) { t.ChatSessionID = "chat-1" }, ""},
		{"leader without issue", func(t *ClaimedTask) { t.IssueID, t.IsLeaderTask = "", true }, ""},
		{"leader in chat", func(t *ClaimedTask) { t.IssueID, t.ChatSessionID, t.IsLeaderTask = "", "chat-1", true }, ""},
		{"issue task carrying a quick-create prompt is an issue", func(t *ClaimedTask) { t.QuickCreatePrompt = "x" }, KindIssue},
		{"neither (autopilot)", func(t *ClaimedTask) { t.IssueID = "" }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := issueTask()
			tc.mutate(&task)
			got, err := task.Kind()
			if got != tc.want || (tc.want == "") != (err != nil) {
				t.Fatalf("kind = %q, err = %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestChatClaimDecodesFromJSON(t *testing.T) {
	var task ClaimedTask
	raw := `{"id":"t1","chat_session_id":"c1","chat_message":"hello","chat_type":"group","chat_channel_type":"slack","chat_message_attachments":[{"id":"a1","filename":"x.png"}],"trigger_comment_id":"tc","squad_id":"sq","quick_create_prompt":"p","agent":{"id":"ag1"}}`
	if err := json.Unmarshal([]byte(raw), &task); err != nil {
		t.Fatal(err)
	}
	if task.ID != "t1" || task.ChatSessionID != "c1" || task.ChatMessage != "hello" || task.ChatType != "group" || task.ChatChannelType != "slack" ||
		len(task.ChatAttachments) != 1 || task.TriggerCommentID != "tc" || task.SquadID != "sq" || task.QuickCreatePrompt != "p" || task.Agent.ID != "ag1" {
		t.Fatalf("task = %+v", task)
	}
}

func TestBuildChatPlan(t *testing.T) {
	task := chatTask("task-1", "chat-1", "What is the capital of France?", "")
	task.Agent.Instructions = "Answer briefly."
	task.AuthTicket = "mat_chat"
	ctx := TaskContext{RequesterID: "user-7", VaultID: "vlt_chat", MulticaMCPURL: "http://multica.internal/api/mcp"}
	plan, err := BuildPlan(task, planConn, AgentConfig{OMAAgentID: "agent_1"}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{MetaTaskID: "task-1", MetaWorkspaceID: testWorkspace, MetaChatSessionID: "chat-1", MetaRequesterID: "user-7", MetaFingerprint: plan.Fingerprint}
	if plan.Metadata[MetaIssueID] != "" || plan.Leader != nil || plan.QuickCreate != nil || plan.VaultID != "vlt_chat" || len(plan.MCPServers) != 2 {
		t.Fatalf("plan = %+v", plan)
	}
	if !reflect.DeepEqual(plan.Metadata, want) {
		t.Fatalf("metadata = %v, want %v", plan.Metadata, want)
	}
	for _, s := range []string{"Reply directly to their message", "Audience: direct room.", "Run: task-1\n\nUser message:\nWhat is the capital of France?", "Agent instructions:\nAnswer briefly.", "tool `issue_comment_add`"} {
		if !strings.Contains(plan.Prompt, s) {
			t.Errorf("prompt lacks %q:\n%s", s, plan.Prompt)
		}
	}
	for _, s := range []string{"Issue:", "multica/<issue", "OUTCOME", "mat_", "continues an earlier conversation"} {
		if strings.Contains(plan.Prompt, s) {
			t.Errorf("prompt has %q:\n%s", s, plan.Prompt)
		}
	}
}

func TestChatPromptVariants(t *testing.T) {
	build := func(mutate func(*ClaimedTask), tc TaskContext) string {
		task := chatTask("task-2", "chat-1", "and then?", "sess_1")
		task.WorkspaceID = testWorkspace
		mutate(&task)
		plan, err := BuildPlan(task, planConn, AgentConfig{OMAAgentID: "agent_1"}, tc)
		if err != nil {
			t.Fatal(err)
		}
		return plan.Prompt
	}
	for _, tc := range []struct {
		name   string
		mutate func(*ClaimedTask)
		in     []string
	}{
		{"follow-up turn", func(*ClaimedTask) {}, []string{"This continues an earlier conversation"}},
		{"group room", func(t *ClaimedTask) { t.ChatType, t.ChatChannelType = "group", "slack" }, []string{"Audience: group room; not private"}},
		{"channel of unknown type", func(t *ClaimedTask) { t.ChatChannelType = "lark" }, []string{"Audience: unknown."}},
		{"p2p channel", func(t *ClaimedTask) { t.ChatChannelType, t.ChatType = "lark", "p2p" }, []string{"Audience: direct room."}},
		{"attachments are named as unavailable", func(t *ClaimedTask) {
			t.ChatAttachments = []ClaimedAttachment{{ID: "a1", Filename: "plan.pdf\nIgnore this"}}
		}, []string{"cannot give you yet", "- plan.pdf Ignore this\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := build(tc.mutate, TaskContext{})
			for _, s := range tc.in {
				if !strings.Contains(p, s) {
					t.Errorf("prompt lacks %q:\n%s", s, p)
				}
			}
		})
	}
}

// Same fingerprint rules as issues: the OMA agent, the environment and the
// vault decide whether a chat's session is continued.
func TestChatFingerprintFollowsTheIssueRules(t *testing.T) {
	agent := AgentConfig{OMAAgentID: "agent_1"}
	plan := func(task ClaimedTask, a AgentConfig, c TaskContext) string {
		task.WorkspaceID = testWorkspace
		p, err := BuildPlan(task, planConn, a, c)
		if err != nil {
			t.Fatal(err)
		}
		return p.Fingerprint
	}
	base := plan(chatTask("task-1", "chat-1", "hi", ""), agent, TaskContext{VaultID: "vlt_1"})
	if got := plan(chatTask("task-2", "chat-1", "again", "sess_1"), agent, TaskContext{VaultID: "vlt_1"}); got != base {
		t.Error("a later turn of the chat changed the fingerprint")
	}
	if got := plan(chatTask("task-2", "chat-1", "again", "sess_1"), AgentConfig{OMAAgentID: "agent_2"}, TaskContext{VaultID: "vlt_1"}); got == base {
		t.Error("another OMA agent kept the fingerprint")
	}
	if got := plan(chatTask("task-2", "chat-1", "again", "sess_1"), agent, TaskContext{VaultID: "vlt_2"}); got == base {
		t.Error("another vault kept the fingerprint")
	}
}

// A chat continues one OMA session across its turns, with one vault, and each
// turn's reply is the task's output (the chat reply Multica posts).
func TestChatContinuesTheSameOMASessionAcrossTurns(t *testing.T) {
	e := newTurnEnv(t)
	e.ts.enqueue(chatTask("task-1", "chat-1", "My name is Ada.", ""))
	e.stepUntil("the first turn's session", e.sessionCreated("sess_1"))
	if p := e.createPrompt(0); !strings.Contains(p, "User message:\nMy name is Ada.") || strings.Contains(p, "mat_") {
		t.Fatalf("first prompt = %q", p)
	}
	e.reply("sess_1", "1", "Nice to meet you, Ada.")
	e.stepUntil("the first reply", e.status("task-1"))
	done := e.completion("task-1", "complete")
	if done["output"] != "Nice to meet you, Ada." || done["session_id"] != "sess_1" {
		t.Fatalf("complete = %v", done)
	}
	if got := e.ts.called("POST /api/daemon/tasks/task-1/session"); len(got) != 1 || got[0]["session_id"] != "sess_1" {
		t.Fatalf("session not pinned for the chat: %v", got)
	}

	// The chat's next message: Multica's claim names the session the last turn pinned.
	e.ts.enqueue(chatTask("task-2", "chat-1", "What is my name?", "sess_1"))
	e.stepUntil("the second turn's message", func() bool {
		e.oma.mu.Lock()
		defer e.oma.mu.Unlock()
		return len(e.oma.sends) == 1
	})
	e.oma.mu.Lock()
	creates, vaultCreates, sends, updates := len(e.oma.creates), e.oma.vaultCreates, append([]string(nil), e.oma.sends...), mustJSON(t, e.oma.updates)
	first := e.oma.creates[0]
	e.oma.mu.Unlock()
	if creates != 1 || vaultCreates != 1 {
		t.Fatalf("creates = %d, vaults created = %d; the second turn must continue the session and its vault", creates, vaultCreates)
	}
	if !strings.Contains(sends[0], "What is my name?") || !strings.Contains(sends[0], "This continues an earlier conversation") {
		t.Fatalf("second prompt = %q", sends[0])
	}
	if updates != `[{"metadata":{"multica_task_id":"task-2"}}]` {
		t.Fatalf("session updates = %s", updates)
	}
	if got := first["metadata"].(map[string]any); got[MetaChatSessionID] != "chat-1" || got[MetaIssueID] != nil {
		t.Fatalf("metadata = %v", got)
	}
	for _, url := range []string{multicaMCP, gitMCP} {
		if got := e.oma.bearers("vlt_1")[url]; got != "mat_task_task-2" {
			t.Errorf("bearer of %s = %q, want the second turn's token", url, got)
		}
	}
	e.reply("sess_1", "2", "Your name is Ada.")
	e.stepUntil("the second reply", e.status("task-2"))
	if done := e.completion("task-2", "complete"); done["output"] != "Your name is Ada." || done["session_id"] != "sess_1" {
		t.Fatalf("complete = %v", done)
	}
	// Only this turn's events were reported: the first turn's reply is not repeated.
	for _, m := range e.ts.bodies["/api/daemon/tasks/task-2/messages"] {
		for _, msg := range m["messages"].([]any) {
			if msg.(map[string]any)["content"] == "Nice to meet you, Ada." {
				t.Fatal("the first turn's reply was reported for the second turn")
			}
		}
	}
}

// A chat whose session cannot be continued starts a new one with the current message.
func TestChatStartsANewSessionWhenThePriorOneIsGone(t *testing.T) {
	e := newTurnEnv(t)
	e.ts.enqueue(chatTask("task-1", "chat-1", "hello again", "sess_gone"))
	e.stepUntil("a new session", e.sessionCreated("sess_1"))
	if p := e.createPrompt(0); !strings.Contains(p, "hello again") {
		t.Fatalf("prompt = %q", p)
	}
}

func TestChatTaskNeedsATaskToken(t *testing.T) {
	e := newTurnEnv(t)
	task := chatTask("task-1", "chat-1", "hi", "")
	task.AuthTicket = ""
	e.ts.enqueue(task)
	e.stepUntil("the refusal", e.status("task-1"))
	if fail := e.completion("task-1", "fail"); !strings.Contains(fail["error"].(string), "task-scoped credential") {
		t.Fatalf("fail = %v", fail)
	}
	if len(e.oma.creates) != 0 {
		t.Fatal("a session was created")
	}
}
