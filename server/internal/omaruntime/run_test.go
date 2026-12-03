package omaruntime

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// interrupt records what OMA writes when a turn's Work run fails: the
// session.error with its retries exhausted, then the idle event. Both carry
// the time of the messages sent into the session, so a continuation sent
// afterwards is visible to the run's next read.
func (h *harness) interrupt(session, id, message string) {
	h.oma.add(session, id+"_error", "session.error", "2026-01-01T00:00:00Z", map[string]any{
		"error": map[string]any{"type": "unknown_error", "message": message, "retry_status": map[string]string{"type": "exhausted"}},
	})
	h.oma.idle(session, id, "2026-01-01T00:00:00Z", "retries_exhausted")
}

func (h *harness) finish(session, suffix, reply string) {
	h.oma.message(session, "evt_reply_"+suffix, "2026-01-01T00:00:01Z", reply)
	h.oma.idle(session, "evt_idle_"+suffix, "2026-01-01T00:00:02Z", "end_turn")
}

func TestInterruptedTurnIsContinuedOnceInTheSameSession(t *testing.T) {
	h, r := startOnLog(t, 100)
	h.oma.message("sess_1", "evt_partial", "2026-01-01T00:00:00Z", "starting")
	h.interrupt("sess_1", "evt_idle_1", "Work run failed")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunSubmitted || r.Failure != "" || !r.Resumed {
		t.Fatalf("run after the interruption = %+v", r)
	}
	if !reflect.DeepEqual(h.oma.sends, []string{ContinuationPrompt}) || len(h.oma.creates) != 1 {
		t.Fatalf("sends = %q, creates = %d; want one continuation in the same session", h.oma.sends, len(h.oma.creates))
	}
	h.finish("sess_1", "2", "finished")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if !r.Completed() || r.Output != "finished" {
		t.Fatalf("run = %+v", r)
	}
	for _, sent := range h.oma.sends {
		if sent == r.Plan.Prompt {
			t.Fatal("the original prompt was replayed")
		}
	}
	if len(h.oma.sends) != 1 {
		t.Fatalf("sends = %q", h.oma.sends)
	}
}

func TestSecondInterruptionFailsTheTask(t *testing.T) {
	h, r := startOnLog(t, 100)
	h.interrupt("sess_1", "evt_idle_1", "Work run failed")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	h.interrupt("sess_1", "evt_idle_2", "Work run failed")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunFinished || r.Completed() || r.Failure != "Work run failed" {
		t.Fatalf("run = %+v", r)
	}
	if len(h.oma.sends) != 1 {
		t.Fatalf("sends = %q; a second interruption must not send another continuation", h.oma.sends)
	}
}

func TestOtherRetriesExhaustedTurnsFail(t *testing.T) {
	for _, tc := range []struct {
		name, message string
	}{
		{"finalization failed", "Work finalization failed"},
		{"another error", "model overloaded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, r := startOnLog(t, 100)
			h.interrupt("sess_1", "evt_idle_1", tc.message)
			if err := h.advance(r); err != nil {
				t.Fatal(err)
			}
			if r.State != RunFinished || r.Failure != tc.message || len(h.oma.sends) != 0 {
				t.Fatalf("run = %+v, sends = %q", r, h.oma.sends)
			}
		})
	}
	t.Run("retries_exhausted without an error", func(t *testing.T) {
		h, r := startOnLog(t, 100)
		h.oma.idle("sess_1", "evt_idle_1", "2026-01-01T00:00:00Z", "retries_exhausted")
		if err := h.advance(r); err != nil {
			t.Fatal(err)
		}
		if r.State != RunFinished || r.Failure == "" || len(h.oma.sends) != 0 {
			t.Fatalf("run = %+v, sends = %q", r, h.oma.sends)
		}
	})
}

// The continuation's intent is journaled before it is sent, and an unconfirmed
// send is never repeated: the session's history says whether it arrived.
func TestContinuationIsNeverSentTwiceAcrossARestart(t *testing.T) {
	h, r := startOnLog(t, 100)
	h.oma.sendStatus = http.StatusInternalServerError
	h.interrupt("sess_1", "evt_idle_1", "Work run failed")
	if err := h.advance(r); err == nil {
		t.Fatal("an unconfirmed send was reported as done")
	}
	if len(h.oma.sends) != 1 || r.State != RunContinuing {
		t.Fatalf("sends = %q, run = %+v", h.oma.sends, r)
	}
	for range 3 {
		h.restart()
		r = h.run("task-1")
		if err := h.advance(r); err == nil || !strings.Contains(err.Error(), "continuation not yet confirmed") {
			t.Fatalf("advance = %v", err)
		}
	}
	if len(h.oma.sends) != 1 {
		t.Fatalf("sends = %q after restarts", h.oma.sends)
	}
	// The send did arrive: the history shows it, and the run goes on.
	h.oma.add("sess_1", "evt_continuation", "user.message", "2026-01-01T00:00:00Z", map[string]any{"content": []map[string]string{{"type": "text", "text": ContinuationPrompt}}})
	h.finish("sess_1", "2", "finished")
	h.restart()
	r = h.run("task-1")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if !r.Completed() || r.Output != "finished" || len(h.oma.sends) != 1 {
		t.Fatalf("run = %+v, sends = %q", r, h.oma.sends)
	}
}

func TestUnconfirmedContinuationTimesOut(t *testing.T) {
	h, r := startOnLog(t, 100)
	h.oma.sendStatus = http.StatusInternalServerError
	h.interrupt("sess_1", "evt_idle_1", "Work run failed")
	_ = h.advance(r)
	r.SubmissionDeadline = time.Now().Add(-time.Second)
	h.oma.sendStatus = 0
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunFinished || r.Failure != "OMA execution deadline exceeded" || len(h.oma.sends) != 1 {
		t.Fatalf("run = %+v, sends = %q", r, h.oma.sends)
	}
}

func TestRejectedContinuationFailsTheTask(t *testing.T) {
	h, r := startOnLog(t, 100)
	h.oma.sendStatus = http.StatusConflict
	h.interrupt("sess_1", "evt_idle_1", "Work run failed")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunFinished || !strings.Contains(r.Failure, "rejected the continuation") {
		t.Fatalf("run = %+v", r)
	}
}

func TestRateLimitedContinuationWaitsThenSendsOnce(t *testing.T) {
	h, r := startOnLog(t, 100)
	h.oma.sendStatus = http.StatusTooManyRequests
	h.interrupt("sess_1", "evt_idle_1", "Work run failed")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunInterrupted || r.RetryAt.IsZero() {
		t.Fatalf("run = %+v", r)
	}
	// A crash here leaves the decision journaled and nothing sent twice.
	h.restart()
	r = h.run("task-1")
	r.RetryAt = time.Time{}
	h.oma.sendStatus = 0
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunSubmitted || len(h.oma.sends) != 2 || h.oma.sends[1] != ContinuationPrompt {
		t.Fatalf("run = %+v, sends = %q", r, h.oma.sends)
	}
}

func TestRequiresActionNamesItsFix(t *testing.T) {
	h, r := startOnLog(t, 100)
	h.oma.idle("sess_1", "evt_idle_1", "2026-01-01T00:00:00Z", "requires_action")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunFinished || !strings.Contains(r.Failure, "always_allow") {
		t.Fatalf("run = %+v", r)
	}
}

func mcpPlan(t *testing.T, taskID, prior, multicaURL string) SessionPlan {
	t.Helper()
	conn := testConnection("http://oma.test/v1")
	conn.GitGatewayURL = "http://git-gw.internal/mcp"
	plan, err := BuildPlan(testTask(taskID, prior), conn, AgentConfig{OMAAgentID: testAgent}, TaskContext{IssueTitle: "Fix it", VaultID: "vlt_issue", MulticaMCPURL: multicaURL})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestContinuedSessionGetsChangedMCPServers(t *testing.T) {
	servers := func(urls ...string) []any {
		var out []any
		for i, u := range urls {
			out = append(out, map[string]any{"type": "url", "name": []string{"multica", "git"}[i], "url": u})
		}
		return out
	}
	for _, tc := range []struct {
		name       string
		onSession  []any
		wantUpdate bool
	}{
		{"same servers", servers("http://multica.internal/api/mcp", "http://git-gw.internal/mcp"), false},
		{"same servers in another order", []any{servers("http://multica.internal/api/mcp", "http://git-gw.internal/mcp")[1], servers("http://multica.internal/api/mcp", "http://git-gw.internal/mcp")[0]}, false},
		{"Multica URL changed", servers("http://old.example/api/mcp", "http://git-gw.internal/mcp"), true},
		{"git gateway missing", servers("http://multica.internal/api/mcp")[:1], true},
		{"none yet", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := setup(t)
			h.priorSession("idle", nil)
			h.oma.sessions["sess_prior"].mcpServers = tc.onSession
			plan := mcpPlan(t, "task-2", "sess_prior", "http://multica.internal/api/mcp")
			for k, v := range plan.Metadata {
				h.oma.sessions["sess_prior"].metadata[k] = v // metadata is up to date; this case is about the servers
			}
			r, err := h.s.Start("task-2", plan)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.advance(r); err != nil {
				t.Fatal(err)
			}
			if !r.Continued || r.SessionID != "sess_prior" || len(h.oma.creates) != 0 || len(h.oma.sends) != 1 {
				t.Fatalf("run = %+v, creates = %d, sends = %q", r, len(h.oma.creates), h.oma.sends)
			}
			if !tc.wantUpdate {
				if len(h.oma.updates) != 0 {
					t.Fatalf("updates = %v", h.oma.updates)
				}
				return
			}
			want := []map[string]any{{"agent": map[string]any{"mcp_servers": servers("http://multica.internal/api/mcp", "http://git-gw.internal/mcp")}}}
			if got, _ := json.Marshal(h.oma.updates); string(got) != mustJSON(t, want) {
				t.Fatalf("updates = %s, want %s", got, mustJSON(t, want))
			}
			if h.oma.paths[len(h.oma.paths)-3] != "POST /sessions/sess_prior" {
				t.Fatalf("the update did not come before the message: %v", h.oma.paths)
			}
		})
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMCPServersAreOnTheCreateRequest(t *testing.T) {
	h := setup(t)
	r, err := h.s.Start("task-1", mcpPlan(t, "task-1", "", "http://multica.internal/api/mcp"))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	agent := h.oma.creates[0]["agent"].(map[string]any)
	got, want := mustJSON(t, agent["mcp_servers"]), mustJSON(t, []map[string]string{
		{"type": "url", "name": "multica", "url": "http://multica.internal/api/mcp"},
		{"type": "url", "name": "git", "url": "http://git-gw.internal/mcp"},
	})
	if got != want {
		t.Fatalf("mcp_servers = %s, want %s", got, want)
	}
	if _, set := h.oma.creates[0]["tools"]; set {
		t.Fatal("the create replaced the agent's tools")
	}
}

func TestPromptDescribesTheEnvironment(t *testing.T) {
	servers := []MCPServer{{"multica", "http://m/api/mcp"}, {"git", "http://g/mcp"}}
	task := issueTask()
	task.AuthTicket = "mat_secret_value"
	p := prompt(task, planContext, servers, nil)
	for _, want := range []string{
		"no `multica` command", "`issue_comment_add`", "`project_resource_list`", "git clone <url>",
		"`multica/MUL-42-<short-slug>`", "tools of the MCP server `git`",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "mat_") {
		t.Fatalf("prompt holds a token:\n%s", p)
	}
	bare := prompt(task, planContext, nil, nil)
	for _, want := range []string{"no Multica tools are attached", "No merge request tool is attached"} {
		if !strings.Contains(bare, want) {
			t.Errorf("prompt without servers lacks %q:\n%s", want, bare)
		}
	}
	if strings.Contains(bare, "`issue_comment_add`") {
		t.Fatalf("prompt names Multica tools that are not attached:\n%s", bare)
	}
}

// The session keeps the task ID it was created for. OMA's inference proxy and
// the git gateway resolve the requester and the task from it, so a follow-up
// sets its own before its message goes in; the fingerprint is left alone.
func TestContinuedSessionGetsTheFollowUpsTaskMetadata(t *testing.T) {
	h := setup(t)
	h.priorSession("idle", func(m map[string]string) {
		m[MetaTaskID], m[MetaRequesterID], m[MetaIssueID], m[MetaWorkspaceID] = "task-1", "user-old", "issue-1", testWorkspace
	})
	plan := mcpPlan(t, "task-2", "sess_prior", "http://multica.internal/api/mcp")
	plan.Metadata[MetaRequesterID] = "user-new"
	h.oma.sessions["sess_prior"].mcpServers = []any{
		map[string]any{"type": "url", "name": "multica", "url": "http://multica.internal/api/mcp"},
		map[string]any{"type": "url", "name": "git", "url": "http://git-gw.internal/mcp"},
	}
	r, err := h.s.Start("task-2", plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	want := `[{"metadata":{"multica_requester_id":"user-new","multica_task_id":"task-2"}}]`
	if got := mustJSON(t, h.oma.updates); got != want {
		t.Fatalf("updates = %s, want %s", got, want)
	}
	meta := h.oma.sessions["sess_prior"].metadata
	if meta[MetaTaskID] != "task-2" || meta[MetaRequesterID] != "user-new" || meta[MetaFingerprint] != plan.Fingerprint {
		t.Fatalf("session metadata = %v", meta)
	}
	if !r.Continued || len(h.oma.sends) != 1 {
		t.Fatalf("run = %+v, sends = %q", r, h.oma.sends)
	}

	// A requester that is gone from the plan is removed from the session.
	if err := h.s.Done(r); err != nil {
		t.Fatal(err)
	}
	delete(plan.Metadata, MetaRequesterID)
	h.oma.updates = nil
	h.oma.sessions["sess_prior"].statuses = []string{"idle"}
	again, err := h.s.Start("task-3", func() SessionPlan {
		p := plan
		p.Metadata = map[string]string{}
		for k, v := range plan.Metadata {
			p.Metadata[k] = v
		}
		p.Metadata[MetaTaskID] = "task-3"
		return p
	}())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.advance(again); err != nil {
		t.Fatal(err)
	}
	if got, want := mustJSON(t, h.oma.updates), `[{"metadata":{"multica_requester_id":null,"multica_task_id":"task-3"}}]`; got != want {
		t.Fatalf("updates = %s, want %s", got, want)
	}
}
