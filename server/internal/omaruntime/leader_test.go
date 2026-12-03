package omaruntime

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const leaderDelegation = "OUTCOME: action\nREASON: API work\n[@Bob](mention://agent/bob) fix the handler."

func leaderTask(id string) ClaimedTask {
	t := bridgeTask(id, `{"oma_agent_id":"agent_1"}`)
	t.IsLeaderTask = true
	t.TriggerCommentID = "comment-1"
	t.Agent.Instructions = "## Squad Operating Protocol\nCoordinate."
	return t
}

// pendingLeader claims a leader task and has OMA finish its turn with reply;
// nothing is delivered yet.
func pendingLeader(t *testing.T, reply string) *turnEnv {
	t.Helper()
	e := newTurnEnv(t)
	e.ts.enqueue(leaderTask("task-1"))
	e.stepUntil("the leader's session", e.sessionCreated("sess_1"))
	e.reply("sess_1", "1", reply)
	return e
}

func (e *turnEnv) journaledDelivery() *Delivery {
	e.t.Helper()
	raw, _ := e.journal.load(nil)
	j, err := DecodeJournal(raw)
	if err != nil || len(j.Runs) != 1 {
		e.t.Fatalf("journal = %s, err = %v", raw, err)
	}
	if strings.Contains(string(raw), "mat_") {
		e.t.Fatalf("the journal holds a task token: %s", raw)
	}
	return j.Runs[0].Delivery
}

func TestParseLeaderOutput(t *testing.T) {
	for _, tc := range []struct {
		name, in, outcome, reason, comment string
	}{
		{"action", leaderDelegation, "action", "API work", "[@Bob](mention://agent/bob) fix the handler."},
		{"bold labels", "**OUTCOME:** action\n**REASON:** split\nGo.", "action", "split", "Go."},
		{"no_action drops the comment", "OUTCOME: no_action\nREASON: progress only\nignored text", "no_action", "progress only", ""},
		{"failed", "OUTCOME: failed\nREASON: no roster", "failed", "no roster", ""},
		{"no header is an action with the whole text", "Please do X.", "action", "", "Please do X."},
		{"lowercase and indented", "  outcome: ACTION\n  reason: why\nbody", "action", "why", "body"},
		{"reason must follow the outcome", "OUTCOME: action\nsomething\nREASON: late", "action", "", "something\nREASON: late"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcome, reason, comment := parseLeaderOutput(tc.in)
			if outcome != tc.outcome || reason != tc.reason || comment != tc.comment {
				t.Fatalf("got (%q, %q, %q), want (%q, %q, %q)", outcome, reason, comment, tc.outcome, tc.reason, tc.comment)
			}
		})
	}
}

func TestLeaderPromptCarriesTheHeaderContract(t *testing.T) {
	e := newTurnEnv(t)
	e.ts.enqueue(leaderTask("task-1"))
	e.stepUntil("the session", e.sessionCreated("sess_1"))
	p := e.createPrompt(0)
	for _, s := range []string{
		"You lead a Multica squad on the following issue", "Run: task-1\nIssue: MUL-1", "Fix the build", "Squad Operating Protocol",
		"OUTCOME: action | no_action | failed", "REASON: <one short line>", "the bridge does both from your final message",
		"You may use the Multica tools to read", "tool `issue_comment_add`",
	} {
		if !strings.Contains(p, s) {
			t.Errorf("prompt lacks %q:\n%s", s, p)
		}
	}
	for _, s := range []string{"Complete the following Multica issue", "multica/MUL-1-", "git clone", "mat_"} {
		if strings.Contains(p, s) {
			t.Errorf("prompt has %q:\n%s", s, p)
		}
	}
}

func TestLeaderPromptWithoutMulticaTools(t *testing.T) {
	task := leaderTask("task-1")
	task.WorkspaceID = testWorkspace
	plan, err := BuildPlan(task, Connection{BaseURL: "http://oma/v1", APITicket: "k", EnvironmentID: "env_1", MaxConcurrency: 1}, AgentConfig{OMAAgentID: "agent_1"}, TaskContext{IssueTitle: "T"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.Prompt, "OUTCOME: action | no_action | failed") || strings.Contains(plan.Prompt, "You may use the Multica tools") {
		t.Fatalf("prompt = %s", plan.Prompt)
	}
	if plan.Leader == nil || plan.Leader.IssueID != "issue-1" || plan.Leader.TriggerCommentID != "comment-1" {
		t.Fatalf("leader plan = %+v", plan.Leader)
	}
}

// The delegation is posted in the trigger comment's thread with the task's
// token, which triggers the mentioned members; the evaluation follows, then
// the task completes.
func TestLeaderDelegatesAndRecordsTheEvaluation(t *testing.T) {
	e := pendingLeader(t, leaderDelegation)
	e.stepUntil("completion", e.status("task-1"))
	comments, evaluations, _ := e.ts.written()
	if comments != 1 || evaluations != 1 {
		t.Fatalf("comments = %d, evaluations = %d", comments, evaluations)
	}
	if c := e.ts.comments[0]; c["content"] != "[@Bob](mention://agent/bob) fix the handler." || c["parent_id"] != "comment-1" || c["type"] != "comment" {
		t.Fatalf("comment = %v", c)
	}
	if ev := e.ts.evaluations[0]; ev["outcome"] != "action" || ev["reason"] != "API work" {
		t.Fatalf("evaluation = %v", ev)
	}
	for _, a := range e.ts.authorization {
		if a != "Bearer mat_task_task-1" {
			t.Fatalf("a delivery write used %q, want the task's token", a)
		}
	}
	if done := e.completion("task-1", "complete"); done["session_id"] != "sess_1" || e.ts.taskStatus("task-1") != "completed" {
		t.Fatalf("complete = %v", done)
	}
	if len(e.b.tickets) != 0 {
		t.Fatalf("tickets kept after delivery: %v", e.b.tickets)
	}
}

func TestLeaderWithoutAHeaderStillDelegates(t *testing.T) {
	e := pendingLeader(t, "[@Bob](mention://agent/bob) please look.")
	e.stepUntil("completion", e.status("task-1"))
	if c := e.ts.comments; len(c) != 1 || c[0]["content"] != "[@Bob](mention://agent/bob) please look." {
		t.Fatalf("comments = %v", c)
	}
	if ev := e.ts.evaluations[0]; ev["outcome"] != "action" || !strings.Contains(ev["reason"].(string), "Open Managed Agents bridge") {
		t.Fatalf("evaluation = %v", ev)
	}
}

func TestLeaderNoActionRecordsOnlyTheEvaluation(t *testing.T) {
	e := pendingLeader(t, "OUTCOME: no_action\nREASON: progress only")
	e.stepUntil("completion", e.status("task-1"))
	comments, evaluations, _ := e.ts.written()
	if comments != 0 || evaluations != 1 || e.ts.evaluations[0]["outcome"] != "no_action" || e.ts.taskStatus("task-1") != "completed" {
		t.Fatalf("comments = %d, evaluations = %v, status = %s", comments, e.ts.evaluations, e.ts.taskStatus("task-1"))
	}
}

func TestLeaderActionWithoutACommentFails(t *testing.T) {
	e := pendingLeader(t, "OUTCOME: action\nREASON: forgot")
	e.stepUntil("failure", e.status("task-1"))
	comments, evaluations, _ := e.ts.written()
	fail := e.completion("task-1", "fail")
	if comments != 0 || evaluations != 1 || e.ts.evaluations[0]["outcome"] != "failed" || !strings.Contains(fail["error"].(string), "without a delegation comment") {
		t.Fatalf("comments = %d, evaluations = %v, fail = %v", comments, e.ts.evaluations, fail)
	}
}

// A turn OMA failed delivers nothing: no comment, no evaluation.
func TestLeaderTurnThatFailedInOMADeliversNothing(t *testing.T) {
	e := newTurnEnv(t)
	e.ts.enqueue(leaderTask("task-1"))
	e.stepUntil("the session", e.sessionCreated("sess_1"))
	e.oma.message("sess_1", "evt_m", "2026-01-01T00:00:01Z", leaderDelegation)
	e.oma.idle("sess_1", "evt_i", "2026-01-01T00:00:02Z", "requires_action")
	e.stepUntil("failure", e.status("task-1"))
	if c, ev, _ := e.ts.written(); c != 0 || ev != 0 || e.ts.taskStatus("task-1") != "failed" {
		t.Fatalf("comments = %d, evaluations = %d", c, ev)
	}
}

// The comment's intent is journaled before the POST, with no credential, and
// a response lost after the comment was saved is never answered by a second
// comment, across the next steps and across restarts.
func TestLeaderLostCommentResponseDoesNotRepost(t *testing.T) {
	e := pendingLeader(t, leaderDelegation)
	e.ts.respond["comments"] = func(int) (int, string) {
		if d := e.journaledDelivery(); d == nil || !d.CommentSubmitted || d.Commented {
			t.Errorf("write intent must be durable before the POST: %+v", d)
		}
		return http.StatusBadGateway, `{}`
	}
	e.stepUntil("failure", e.status("task-1"))
	e.restart()
	_ = e.step()
	comments, evaluations, _ := e.ts.written()
	fail := e.completion("task-1", "fail")
	if comments != 1 || !strings.Contains(fail["error"].(string), "could not be confirmed") || e.ts.taskStatus("task-1") != "failed" {
		t.Fatalf("comments = %d, fail = %v", comments, fail)
	}
	if evaluations != 1 || e.ts.evaluations[0]["outcome"] != "failed" {
		t.Fatalf("the evaluation must report the uncertain delivery: %v", e.ts.evaluations)
	}
}

func TestLeaderDelegationBlockedFailsVisibly(t *testing.T) {
	const bobID = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	const aliceID = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	const reply = "OUTCOME: action\nREASON: API work\n[@Bob[API]](mention://agent/" + bobID + ") fix the handler."
	for _, tc := range []struct {
		name, reply, outcomes, wantTarget string
	}{
		{"agent", reply, `[{"target_type":"agent","target_id":"` + bobID + `","status":"blocked","reason_code":"invocation_not_allowed"}]`, "Bob[API] [" + bobID + "]"},
		{"partial dispatch", reply, `[{"target_type":"agent","target_id":"` + aliceID + `","status":"queued"},{"target_type":"agent","target_id":"` + bobID + `","status":"blocked","reason_code":"invocation_not_allowed"}]`, "Bob[API] [" + bobID + "]"},
		{"squad", reply + "\n[@Platform Squad](mention://squad/" + bobID + ") help.", `[{"target_type":"squad","target_id":"` + bobID + `","status":"blocked","reason_code":"invocation_not_allowed"}]`, "Platform Squad [" + bobID + "]"},
		{"unknown label", reply, `[{"target_type":"agent","target_id":"` + aliceID + `","status":"blocked","reason_code":"invocation_not_allowed"}]`, aliceID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := pendingLeader(t, tc.reply)
			e.ts.respond["comments"] = func(int) (int, string) {
				return http.StatusCreated, `{"trigger_outcomes":` + tc.outcomes + `}`
			}
			e.stepUntil("failure", e.status("task-1"))
			fail := e.completion("task-1", "fail")
			if c, _, _ := e.ts.written(); c != 1 || !strings.Contains(fail["error"].(string), "invocation_not_allowed") || !strings.Contains(fail["error"].(string), tc.wantTarget) {
				t.Fatalf("comments = %d, fail = %v", c, fail)
			}
			if ev := e.ts.evaluations; len(ev) != 1 || ev[0]["outcome"] != "failed" || !strings.Contains(ev[0]["reason"].(string), tc.wantTarget) {
				t.Fatalf("the evaluation must identify the blocked target: %v", ev)
			}
		})
	}
}

// A rate-limited evaluation is retried; the delegation is not posted again,
// not even after the blocked-comment failure was already journaled.
func TestLeaderEvaluationRateLimitDoesNotRepostComment(t *testing.T) {
	e := pendingLeader(t, leaderDelegation)
	e.ts.respond["squad-evaluated"] = func(n int) (int, string) {
		if n == 1 {
			return http.StatusTooManyRequests, `{}`
		}
		return http.StatusOK, `{}`
	}
	if err := e.step(); err == nil {
		t.Fatal("expected the rate limit to be reported")
	}
	e.stepUntil("completion", e.status("task-1"))
	if c, ev, _ := e.ts.written(); c != 1 || ev != 1 || e.ts.taskStatus("task-1") != "completed" {
		t.Fatalf("comments = %d, evaluations = %d", c, ev)
	}
}

func TestLeaderEvaluationAfterBlockedCommentSurvivesARateLimit(t *testing.T) {
	e := pendingLeader(t, leaderDelegation)
	e.ts.respond["comments"] = func(int) (int, string) {
		return http.StatusCreated, `{"trigger_outcomes":[{"target_type":"agent","target_id":"bob","status":"blocked","reason_code":"invocation_not_allowed"}]}`
	}
	e.ts.respond["squad-evaluated"] = func(n int) (int, string) {
		if n == 1 {
			return http.StatusTooManyRequests, `{}`
		}
		return http.StatusOK, `{}`
	}
	if err := e.step(); err == nil {
		t.Fatal("expected the rate limit to be reported")
	}
	e.stepUntil("failure", e.status("task-1"))
	ev := e.ts.evaluations
	if c, _, _ := e.ts.written(); c != 1 || len(ev) != 1 || ev[0]["outcome"] != "failed" || e.ts.taskStatus("task-1") != "failed" {
		t.Fatalf("comments = %d, evaluations = %v, status = %s", c, ev, e.ts.taskStatus("task-1"))
	}
}

func TestLeaderLostEvaluationResponseDoesNotReplay(t *testing.T) {
	e := pendingLeader(t, leaderDelegation)
	e.ts.respond["squad-evaluated"] = func(int) (int, string) { return http.StatusBadGateway, `{}` }
	e.stepUntil("failure", e.status("task-1"))
	e.restart()
	_ = e.step()
	c, ev, _ := e.ts.written()
	fail := e.completion("task-1", "fail")
	if c != 1 || ev != 1 || !strings.Contains(fail["error"].(string), "evaluation delivery could not be confirmed") {
		t.Fatalf("comments = %d, evaluations = %d, fail = %v", c, ev, fail)
	}
}

func TestLeaderRejectedEvaluationFailsVisibly(t *testing.T) {
	e := pendingLeader(t, "OUTCOME: no_action\nREASON: progress only")
	e.ts.respond["squad-evaluated"] = func(int) (int, string) { return http.StatusForbidden, `{}` }
	e.stepUntil("failure", e.status("task-1"))
	if c, _, _ := e.ts.written(); c != 0 || !strings.Contains(e.completion("task-1", "fail")["error"].(string), "rejected the squad leader evaluation") {
		t.Fatalf("comments = %d", c)
	}
}

func TestLeaderRejectedCommentFailsWithoutRetry(t *testing.T) {
	e := pendingLeader(t, leaderDelegation)
	e.ts.respond["comments"] = func(int) (int, string) { return http.StatusForbidden, `{}` }
	e.stepUntil("failure", e.status("task-1"))
	fail := e.completion("task-1", "fail")
	if !strings.Contains(fail["error"].(string), "rejected the squad leader comment") || e.ts.counts["comments"] != 1 {
		t.Fatalf("fail = %v, comment requests = %d", fail, e.ts.counts["comments"])
	}
}

// The comment and evaluation went out, then the completion report failed and
// the bridge restarted: only the completion is sent again.
func TestLeaderDeliveryOnceAcrossACrashBeforeCompletion(t *testing.T) {
	e := pendingLeader(t, leaderDelegation)
	e.ts.respond["complete"] = func(n int) (int, string) {
		if n == 1 {
			return http.StatusServiceUnavailable, `{}`
		}
		return http.StatusOK, `{}`
	}
	if err := e.step(); err == nil {
		t.Fatal("expected the failed completion to be reported")
	}
	if c, ev, _ := e.ts.written(); c != 1 || ev != 1 || e.ts.taskStatus("task-1") == "completed" {
		t.Fatalf("comments = %d, evaluations = %d", c, ev)
	}
	for range 2 {
		e.restart()
		if len(e.b.tickets) != 0 {
			t.Fatal("a restart kept a task token")
		}
		_ = e.step()
		if e.ts.taskStatus("task-1") == "completed" {
			break
		}
	}
	c, ev, _ := e.ts.written()
	if c != 1 || ev != 1 || e.ts.taskStatus("task-1") != "completed" {
		t.Fatalf("comments = %d, evaluations = %d, status = %s; the replay must only complete", c, ev, e.ts.taskStatus("task-1"))
	}
}

// A restart before anything was written has no task token to write with, and
// the delegation is not replayed from a guess: the run fails and says so.
func TestLeaderRestartBeforeDeliveryFailsWithoutWriting(t *testing.T) {
	e := pendingLeader(t, leaderDelegation)
	e.restart()
	e.stepUntil("failure", e.status("task-1"))
	if c, ev, _ := e.ts.written(); c != 0 || ev != 0 {
		t.Fatalf("comments = %d, evaluations = %d", c, ev)
	}
	if fail := e.completion("task-1", "fail"); !strings.Contains(fail["error"].(string), "restarted before the squad leader turn was delivered") {
		t.Fatalf("fail = %v", fail)
	}
}

func TestLeaderRestartAfterTheCommentWasSentWarnsAboutRunningMembers(t *testing.T) {
	e := pendingLeader(t, leaderDelegation)
	// The crash came after the comment's intent was journaled: the turn's
	// delivery had begun, and the token it needed died with the process.
	e.b.sessions.Runs()[0].Delivery = &Delivery{CommentSubmitted: true}
	if err := e.b.sessions.persist(); err != nil {
		t.Fatal(err)
	}
	e.restart()
	e.stepUntil("failure", e.status("task-1"))
	if c, ev, _ := e.ts.written(); c != 0 || ev != 0 {
		t.Fatalf("comments = %d, evaluations = %d; nothing may be sent again", c, ev)
	}
	if fail := e.completion("task-1", "fail"); !strings.Contains(fail["error"].(string), "members may already be running") {
		t.Fatalf("fail = %v", fail)
	}
}

func TestLeaderPlanSurvivesTheJournal(t *testing.T) {
	e := pendingLeader(t, leaderDelegation)
	raw, _ := e.journal.load(nil)
	var j Journal
	if err := json.Unmarshal(raw, &j); err != nil || len(j.Runs) != 1 || j.Runs[0].Plan.Leader == nil || j.Runs[0].Plan.Leader.TriggerCommentID != "comment-1" {
		t.Fatalf("journal = %s, err = %v", raw, err)
	}
}
