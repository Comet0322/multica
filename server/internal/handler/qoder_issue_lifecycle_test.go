package handler

import (
	"context"
	"net/http"
	"testing"
	"time"

	db "github.com/multica-ai/multica/server/pkg/db/generated"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestQoderIssueLifecycle(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	for _, scenario := range []string{"success", "claim replay", "edit", "status roundtrip", "reassign", "newer task", "already reviewing", "custom status", "local runtime", "failed", "cancelled", "oma success"} {
		t.Run(scenario, func(t *testing.T) {
			provider := "qoder_cloud"
			initial := "todo"
			if scenario == "local runtime" {
				provider = "claude"
			}
			if scenario == "oma success" {
				provider = "open_managed_agents"
			}
			if scenario == "already reviewing" {
				initial = "in_review"
			}
			if scenario == "custom status" {
				initial = createTestCustomStatus(t, "qoder_custom_active", "started").Key
			}
			runtimeID := dbfx.Runtime(t, "lifecycle runtime", testutil.Cols{"provider": provider})
			agentID := dbfx.Agent(t, "lifecycle agent", runtimeID)
			issueID := dbfx.Issue(t, "Qoder lifecycle", testutil.Cols{"status": initial, "assignee_type": "agent", "assignee_id": agentID})
			taskID := dbfx.Task(t, agentID, testutil.Cols{"issue_id": issueID, "runtime_id": runtimeID, "status": "dispatched", "dispatched_at": time.Now().UTC()})
			if scenario == "claim replay" {
				task, err := testHandler.Queries.GetAgentTask(ctx, parseUUID(taskID))
				if err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if _, err := testHandler.TaskService.StartTaskForClaim(ctx, db.LockAgentTaskStartClaimParams{ID: task.ID, RuntimeID: task.RuntimeID, DispatchedAt: task.DispatchedAt}); err != nil {
						t.Fatal(err)
					}
				}
			} else if _, err := testHandler.TaskService.StartTask(ctx, parseUUID(taskID)); err != nil {
				t.Fatal(err)
			}
			issue, err := testHandler.Queries.GetIssue(ctx, parseUUID(issueID))
			if err != nil {
				t.Fatal(err)
			}
			want := "in_progress"
			if scenario == "local runtime" || scenario == "already reviewing" || scenario == "custom status" {
				want = initial
			}
			if issue.Status != want {
				t.Fatalf("start status = %s, want %s", issue.Status, want)
			}
			switch scenario {
			case "edit":
				dbfx.Exec(t, `UPDATE issue SET title='Human edit', revision=revision+1 WHERE id=$1`, issueID)
			case "status roundtrip":
				dbfx.Exec(t, `UPDATE issue SET status='blocked', revision=revision+1 WHERE id=$1`, issueID)
				dbfx.Exec(t, `UPDATE issue SET status='in_progress', revision=revision+1 WHERE id=$1`, issueID)
			case "reassign":
				dbfx.Exec(t, `UPDATE issue SET assignee_type='member', assignee_id=$2, revision=revision+1 WHERE id=$1`, issueID, testUserID)
			case "newer task":
				dbfx.Task(t, agentID, testutil.Cols{"issue_id": issueID, "runtime_id": runtimeID})
			case "failed":
				if _, err := testHandler.TaskService.FailTask(ctx, parseUUID(taskID), "Qoder failed", "", "", "", "qoder_cloud_execution", false, "", ""); err != nil {
					t.Fatal(err)
				}
			case "cancelled":
				if _, err := testHandler.TaskService.CancelTask(ctx, parseUUID(taskID)); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if _, _, err := testHandler.TaskService.CompleteTaskWithTransition(ctx, parseUUID(taskID), []byte(`{"output":"Ready for review"}`), "", "", "", false, "", ""); err != nil {
					t.Fatal(err)
				}
			}
			issue, err = testHandler.Queries.GetIssue(ctx, parseUUID(issueID))
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "success" || scenario == "claim replay" || scenario == "oma success" {
				want = "in_review"
			}
			if issue.Status != want {
				t.Fatalf("completion status = %s, want %s", issue.Status, want)
			}
			var changes int
			dbfx.QueryRow(t, `SELECT count(*) FROM activity_log WHERE issue_id=$1 AND action='status_changed' AND details->>'source'=$2`, issueID, provider).Scan(&changes)
			expected := 1
			if scenario == "success" || scenario == "claim replay" || scenario == "oma success" {
				expected = 2
			}
			if scenario == "local runtime" || scenario == "already reviewing" || scenario == "custom status" {
				expected = 0
			}
			if changes != expected {
				t.Fatalf("activity count = %d, want %d", changes, expected)
			}
		})
	}
}

// A run's own writes through its task token (comments, status, edits) must not
// stop the server moving the issue to review; anyone else's must. The
// revision the run owns follows its own writes only while nobody else wrote.
func TestQoderIssueLifecycleOwnWrites(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	type actor struct {
		agent bool
		do    string // comment, title, in_review, blocked, reassign
	}
	agent := func(do string) actor { return actor{agent: true, do: do} }
	person := func(do string) actor { return actor{do: do} }
	cases := []struct {
		name    string
		actions []actor
		want    string
	}{
		{"agent comments", []actor{agent("comment")}, "in_review"},
		{"agent comments twice", []actor{agent("comment"), agent("comment")}, "in_review"},
		{"agent edits title", []actor{agent("title")}, "in_review"},
		{"agent comments and edits", []actor{agent("comment"), agent("title"), agent("comment")}, "in_review"},
		{"agent sets review itself", []actor{agent("in_review")}, "in_review"},
		{"agent blocks itself", []actor{agent("comment"), agent("blocked")}, "blocked"},
		{"person comments", []actor{person("comment")}, "in_progress"},
		{"person edits title", []actor{person("title")}, "in_progress"},
		{"person comments between agent comments", []actor{agent("comment"), person("comment"), agent("comment")}, "in_progress"},
		{"person comments after agent", []actor{agent("comment"), person("comment")}, "in_progress"},
		{"person comments before agent", []actor{person("comment"), agent("comment")}, "in_progress"},
		{"person reassigns after agent comment", []actor{agent("comment"), person("reassign")}, "in_progress"},
	}
	for _, provider := range []string{"qoder_cloud", "open_managed_agents"} {
		for _, tc := range cases {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				runtimeID := dbfx.Runtime(t, "own writes runtime", testutil.Cols{"provider": provider})
				agentID := dbfx.Agent(t, "own writes agent", runtimeID)
				issueID := dbfx.Issue(t, "Own writes", testutil.Cols{"status": "todo", "assignee_type": "agent", "assignee_id": agentID})
				taskID := dbfx.Task(t, agentID, testutil.Cols{"issue_id": issueID, "runtime_id": runtimeID, "status": "dispatched", "dispatched_at": time.Now().UTC()})
				if _, err := testHandler.TaskService.StartTask(ctx, parseUUID(taskID)); err != nil {
					t.Fatal(err)
				}
				for i, a := range tc.actions {
					var req *http.Request
					call := testHandler.UpdateIssue
					switch a.do {
					case "comment":
						req = newRequest(http.MethodPost, "/api/issues/"+issueID+"/comments", map[string]any{"content": "note"})
						call = testHandler.CreateComment
					case "title":
						req = newRequest(http.MethodPut, "/api/issues/"+issueID, map[string]any{"title": "Retitled " + string(rune('a'+i))})
					case "in_review", "blocked":
						req = newRequest(http.MethodPut, "/api/issues/"+issueID, map[string]any{"status": a.do})
					case "reassign":
						req = newRequest(http.MethodPut, "/api/issues/"+issueID, map[string]any{"assignee_type": "member", "assignee_id": testUserID})
					}
					if a.agent {
						req.Header.Set("X-Agent-ID", agentID)
						req.Header.Set("X-Task-ID", taskID)
					}
					if w := testutil.Call(t, call, withURLParam(req, "id", issueID)); w.Code >= 300 {
						t.Fatalf("%v %s: status %d: %s", a, a.do, w.Code, w.Body.String())
					}
				}
				// The agent's requests really were the agent's, under its task.
				wantAgentComments := 0
				for _, a := range tc.actions {
					if a.agent && a.do == "comment" {
						wantAgentComments++
					}
				}
				if n := dbfx.Count(t, `SELECT count(*) FROM comment WHERE issue_id=$1 AND author_type='agent' AND author_id=$2 AND source_task_id=$3`, issueID, agentID, taskID); n != wantAgentComments {
					t.Fatalf("agent comments under its task = %d, want %d", n, wantAgentComments)
				}
				if _, _, err := testHandler.TaskService.CompleteTaskWithTransition(ctx, parseUUID(taskID), []byte(`{"output":"done"}`), "", "", "", false, "", ""); err != nil {
					t.Fatal(err)
				}
				var got string
				dbfx.QueryRow(t, `SELECT status FROM issue WHERE id=$1`, issueID).Scan(&got)
				if got != tc.want {
					t.Fatalf("status after completion = %s, want %s", got, tc.want)
				}
			})
		}
	}
}

// Completion must hold the issue before it writes the task row: a run's own
// write holds the issue and then advances the marker on the task row.
func TestQoderIssueCompletionLocksIssueBeforeTask(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	runtimeID := dbfx.Runtime(t, "lock order runtime", testutil.Cols{"provider": "open_managed_agents"})
	agentID := dbfx.Agent(t, "lock order agent", runtimeID)
	issueID := dbfx.Issue(t, "Lock order", testutil.Cols{"status": "todo", "assignee_type": "agent", "assignee_id": agentID})
	taskID := dbfx.Task(t, agentID, testutil.Cols{"issue_id": issueID, "runtime_id": runtimeID, "status": "dispatched", "dispatched_at": time.Now().UTC()})
	if _, err := testHandler.TaskService.StartTask(ctx, parseUUID(taskID)); err != nil {
		t.Fatal(err)
	}

	// Stand in for a run's write in flight: it holds the issue row.
	writer, err := testPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `SELECT 1 FROM issue WHERE id=$1 FOR UPDATE`, issueID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := testHandler.TaskService.CompleteTaskWithTransition(ctx, parseUUID(taskID), []byte(`{"output":"done"}`), "", "", "", false, "", "")
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for dbfx.Count(t, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("completion did not wait for the issue lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Completion is waiting for the issue; it must not hold the task row.
	probe, err := testPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := probe.Exec(ctx, `SELECT 1 FROM agent_task_queue WHERE id=$1 FOR UPDATE NOWAIT`, taskID); err != nil {
		probe.Rollback(ctx)
		t.Fatalf("completion holds the task row while waiting for the issue: %v", err)
	}
	probe.Rollback(ctx)
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
