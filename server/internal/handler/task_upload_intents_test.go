package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func uploadIntentRequest(method, path string, body any, taskID, intentID string) *http.Request {
	req := newOwnerDaemonRequest(method, path, body)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("taskId", taskID)
	if intentID != "" {
		rctx.URLParams.Add("intentId", intentID)
	}
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
}

func TestTaskUploadIntentsAreListedAndSettledOnce(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	agentID, runtimeID, _ := createRuntimeGuardAgent(t, ctx)
	issueID := dbfx.Issue(t, "upload intents")
	running := testutil.Cols{"issue_id": issueID, "runtime_id": runtimeID, "status": "running", "started_at": testutil.Raw("now()")}
	taskID := dbfx.Task(t, agentID, running)
	otherTaskID := dbfx.Task(t, agentID, running)
	commentTarget := uuid.NewString()
	var first, second, foreign string
	dbfx.QueryRow(t, `INSERT INTO task_upload_intent (task_id, workspace_id, path, target_type, target_id) VALUES ($1, $2, '/mnt/session/outputs/a.md', 'comment', $3) RETURNING id`, taskID, testWorkspaceID, commentTarget).Scan(&first)
	dbfx.QueryRow(t, `INSERT INTO task_upload_intent (task_id, workspace_id, path, target_type) VALUES ($1, $2, '/mnt/session/outputs/b.zip', 'skill') RETURNING id`, taskID, testWorkspaceID).Scan(&second)
	dbfx.QueryRow(t, `INSERT INTO task_upload_intent (task_id, workspace_id, path, target_type) VALUES ($1, $2, '/mnt/session/outputs/c.png', 'chat_reply') RETURNING id`, otherTaskID, testWorkspaceID).Scan(&foreign)
	t.Cleanup(func() { dbfx.Exec(t, `DELETE FROM task_upload_intent WHERE task_id IN ($1, $2)`, taskID, otherTaskID) })

	list := func() []TaskUploadIntentResponse {
		w := httptest.NewRecorder()
		testHandler.ListTaskUploadIntents(w, uploadIntentRequest(http.MethodGet, "/api/daemon/tasks/"+taskID+"/upload-intents", nil, taskID, ""))
		if w.Code != http.StatusOK {
			t.Fatalf("list: %d %s", w.Code, w.Body.String())
		}
		var out []TaskUploadIntentResponse
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	settle := func(intentID string, body map[string]any) (int, TaskUploadIntentResponse) {
		w := httptest.NewRecorder()
		testHandler.SettleTaskUploadIntent(w, uploadIntentRequest(http.MethodPost, "/api/daemon/tasks/"+taskID+"/upload-intents/"+intentID+"/settle", body, taskID, intentID))
		var out TaskUploadIntentResponse
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	got := list()
	if len(got) != 2 || got[0].ID != first || got[1].ID != second || got[0].SettledAt != nil || got[0].TargetID == nil || *got[0].TargetID != commentTarget {
		t.Fatalf("list = %+v, want the task's two intents, oldest first, unsettled", got)
	}

	result := uuid.NewString()
	if code, row := settle(first, map[string]any{"outcome": "uploaded", "result_id": result}); code != http.StatusOK || row.Outcome == nil || *row.Outcome != "uploaded" || row.ResultID == nil || *row.ResultID != result || row.SettledAt == nil {
		t.Fatalf("settle uploaded: %d %+v", code, row)
	}
	// The first outcome stays: settling again, even differently, returns it.
	if code, row := settle(first, map[string]any{"outcome": "skipped", "note": "later"}); code != http.StatusOK || *row.Outcome != "uploaded" || row.Note != nil {
		t.Fatalf("second settle changed the intent: %d %+v", code, row)
	}
	if code, row := settle(second, map[string]any{"outcome": "skipped", "note": "no such file"}); code != http.StatusOK || *row.Outcome != "skipped" || row.Note == nil || *row.Note != "no such file" || row.ResultID != nil {
		t.Fatalf("settle skipped: %d %+v", code, row)
	}
	got = list()
	if got[0].Outcome == nil || got[1].Outcome == nil {
		t.Fatalf("list after settling = %+v", got)
	}

	for name, tc := range map[string]struct {
		id   string
		body map[string]any
		want int
	}{
		"another task's intent":      {foreign, map[string]any{"outcome": "skipped"}, http.StatusNotFound},
		"unknown intent":             {uuid.NewString(), map[string]any{"outcome": "skipped"}, http.StatusNotFound},
		"bad intent id":              {"not-a-uuid", map[string]any{"outcome": "skipped"}, http.StatusBadRequest},
		"unknown outcome":            {second, map[string]any{"outcome": "done"}, http.StatusBadRequest},
		"uploaded without a result":  {second, map[string]any{"outcome": "uploaded"}, http.StatusBadRequest},
		"result that is not a UUID":  {second, map[string]any{"outcome": "uploaded", "result_id": "x"}, http.StatusBadRequest},
		"note longer than the limit": {second, map[string]any{"outcome": "skipped", "note": string(make([]byte, maxUploadIntentNote+1))}, http.StatusBadRequest},
	} {
		if code, _ := settle(tc.id, tc.body); code != tc.want {
			t.Errorf("%s: status %d, want %d", name, code, tc.want)
		}
	}
	var settledForeign bool
	dbfx.QueryRow(t, `SELECT settled_at IS NOT NULL FROM task_upload_intent WHERE id = $1`, foreign).Scan(&settledForeign)
	if settledForeign {
		t.Fatal("another task's intent was settled")
	}
}
