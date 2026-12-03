package omaruntime

import (
	"fmt"
	"strings"
	"testing"
)

// startOnLog creates the run's session and returns the run, its history
// empty like a session OMA just created from initial_events.
func startOnLog(t *testing.T, pageSize int) (*harness, *Run) {
	t.Helper()
	h := setup(t)
	h.oma.pageSize = pageSize
	r := h.start("task-1", "")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunSubmitted || r.SessionID != "sess_1" {
		t.Fatalf("run after create = %+v", r)
	}
	return h, r
}

// advanceRestarting advances the run n times, restarting between steps.
func (h *harness) advanceRestarting(n int) *Run {
	h.t.Helper()
	for range n {
		r := h.run("task-1")
		if r == nil || r.State == RunFinished {
			return r
		}
		if err := h.advance(r); err != nil {
			h.t.Fatal(err)
		}
		h.restart()
	}
	return h.run("task-1")
}

func TestEventsPageForwardThroughHistory(t *testing.T) {
	h, _ := startOnLog(t, 2)
	before := len(h.oma.eventQueries)
	for i := 1; i <= 4; i++ {
		h.oma.message("sess_1", fmt.Sprintf("evt_%d", i), fmt.Sprintf("2026-01-01T00:00:0%dZ", i), fmt.Sprintf("m%d", i))
	}
	h.oma.idle("sess_1", "evt_idle", "2026-01-01T00:00:05Z", "end_turn")
	h.restart()
	r := h.advanceRestarting(5)
	if !r.Completed() || r.Output != "m4" {
		t.Fatalf("run = %+v", r)
	}
	if got := h.texts(); got != "m1,m2,m3,m4" {
		t.Fatalf("messages = %s", got)
	}
	q := h.oma.eventQueries[before:]
	if q[0].Get("page") != "" || q[1].Get("page") != "page_2" || q[2].Get("page") != "page_4" {
		t.Fatalf("page cursor not followed: %v", q)
	}
}

func TestEventsResumeMidPageAfterRestart(t *testing.T) {
	h, r := startOnLog(t, 100)
	h.oma.message("sess_1", "evt_1", "2026-01-01T00:00:01Z", "m1")
	h.oma.message("sess_1", "evt_2", "2026-01-01T00:00:02Z", "m2")
	h.oma.message("sess_1", "evt_3", "2026-01-01T00:00:03Z", "m3")
	h.oma.idle("sess_1", "evt_idle", "2026-01-01T00:00:04Z", "end_turn")
	h.failReport = "m3"
	if err := h.advance(r); err == nil {
		t.Fatal("expected the report to fail")
	}
	h.restart()
	r = h.advanceRestarting(1)
	if got := h.texts(); got != "m1,m2,m3" || !r.Completed() {
		t.Fatalf("messages = %s, run = %+v", got, r)
	}
	if got := h.oma.eventQueries[len(h.oma.eventQueries)-1].Get("created_at[gte]"); got != "2026-01-01T00:00:02Z" {
		t.Fatalf("resume bound = %q", got)
	}
}

func TestEventsResumeAfterFinalPage(t *testing.T) {
	h, _ := startOnLog(t, 2)
	h.oma.message("sess_1", "evt_1", "2026-01-01T00:00:01Z", "m1")
	h.oma.message("sess_1", "evt_2", "2026-01-01T00:00:02Z", "m2")
	h.advanceRestarting(3)
	resumed := len(h.oma.eventQueries)
	h.oma.message("sess_1", "evt_3", "2026-01-01T00:00:03Z", "m3")
	h.oma.idle("sess_1", "evt_idle", "2026-01-01T00:00:04Z", "end_turn")
	r := h.advanceRestarting(2)
	if got := h.texts(); got != "m1,m2,m3" || !r.Completed() {
		t.Fatalf("messages = %s, run = %+v", got, r)
	}
	if q := h.oma.eventQueries[resumed]; q.Get("page") != "" || q.Get("created_at[gte]") != "2026-01-01T00:00:02Z" {
		t.Fatalf("resume query = %v", q)
	}
}

func TestEventsResumeScanKeepsFiltersWithPageCursor(t *testing.T) {
	h, r := startOnLog(t, 2)
	for i := 1; i <= 4; i++ {
		h.oma.message("sess_1", fmt.Sprintf("evt_%d", i), "2026-01-01T00:00:01Z", fmt.Sprintf("m%d", i))
	}
	h.oma.idle("sess_1", "evt_idle", "2026-01-01T00:00:02Z", "end_turn")
	r.Cursor, r.CursorAt, r.Page = "evt_3", "2026-01-01T00:00:01Z", ""
	if err := h.s.persist(); err != nil {
		t.Fatal(err)
	}
	h.restart()
	before := len(h.oma.eventQueries)
	r = h.advanceRestarting(2)
	if got := h.texts(); got != "m4" || !r.Completed() {
		t.Fatalf("messages = %s, run = %+v", got, r)
	}
	queries := h.oma.eventQueries[before:]
	for i, q := range queries {
		if q.Get("created_at[gte]") != "2026-01-01T00:00:01Z" || q.Get("limit") != "100" {
			t.Errorf("request %d dropped the resume filters: %v", i, q)
		}
	}
	if len(queries) != 3 || queries[2].Get("page") != "page_4" {
		t.Fatalf("requests = %v", queries)
	}
}

func TestEventsSharingTimestampAreReportedOnce(t *testing.T) {
	h, r := startOnLog(t, 100)
	h.oma.message("sess_1", "evt_1", "2026-01-01T00:00:01Z", "m1")
	h.oma.message("sess_1", "evt_2", "2026-01-01T00:00:01Z", "m2")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	h.restart()
	h.oma.message("sess_1", "evt_3", "2026-01-01T00:00:01Z", "m3")
	h.oma.idle("sess_1", "evt_idle", "2026-01-01T00:00:02Z", "end_turn")
	r = h.advanceRestarting(1)
	if got := h.texts(); got != "m1,m2,m3" || !r.Completed() {
		t.Fatalf("messages = %s, run = %+v", got, r)
	}
	seen := map[string]bool{}
	for i, m := range h.messages {
		if seen[m.IdempotencyKey] {
			t.Fatalf("duplicate idempotency key %s", m.IdempotencyKey)
		}
		seen[m.IdempotencyKey] = true
		if m.Seq != i+1 {
			t.Fatalf("message %d has seq %d", i, m.Seq)
		}
	}
	if !seen["oma:evt_2"] {
		t.Fatalf("idempotency keys = %v", seen)
	}
}

func TestEventsTerminalMapping(t *testing.T) {
	for _, tc := range []struct {
		name    string
		events  func(*fakeOMA)
		failure string // empty: completed
	}{
		{"end_turn", func(f *fakeOMA) { f.idle("sess_1", "evt_end", "2026-01-01T00:00:02Z", "end_turn") }, ""},
		{"requires_action", func(f *fakeOMA) { f.idle("sess_1", "evt_end", "2026-01-01T00:00:02Z", "requires_action") }, "requires_action"},
		{"retries_exhausted", func(f *fakeOMA) { f.idle("sess_1", "evt_end", "2026-01-01T00:00:02Z", "retries_exhausted") }, "retries_exhausted"},
		{"budget_reached", func(f *fakeOMA) { f.idle("sess_1", "evt_end", "2026-01-01T00:00:02Z", "budget_reached") }, "budget_reached"},
		{"terminated", func(f *fakeOMA) { f.add("sess_1", "evt_end", "session.status_terminated", "2026-01-01T00:00:02Z", nil) }, "terminated"},
		{"deleted", func(f *fakeOMA) { f.add("sess_1", "evt_end", "session.deleted", "2026-01-01T00:00:02Z", nil) }, "terminated"},
		{"error then end_turn", func(f *fakeOMA) {
			f.add("sess_1", "evt_err", "session.error", "2026-01-01T00:00:02Z", map[string]any{"error": map[string]any{"type": "model_overloaded_error", "message": "model overloaded", "retry_status": map[string]string{"type": "exhausted"}}})
			f.idle("sess_1", "evt_end", "2026-01-01T00:00:03Z", "end_turn")
		}, "model overloaded"},
		{"retrying error then end_turn", func(f *fakeOMA) {
			f.add("sess_1", "evt_err", "session.error", "2026-01-01T00:00:02Z", map[string]any{"error": map[string]any{"type": "model_overloaded_error", "message": "model overloaded", "retry_status": map[string]string{"type": "retrying"}}})
			f.idle("sess_1", "evt_end", "2026-01-01T00:00:03Z", "end_turn")
		}, ""},
		{"rescheduled then end_turn", func(f *fakeOMA) {
			f.add("sess_1", "evt_resched", "session.status_rescheduled", "2026-01-01T00:00:02Z", nil)
			f.idle("sess_1", "evt_end", "2026-01-01T00:00:03Z", "end_turn")
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, r := startOnLog(t, 100)
			h.oma.message("sess_1", "evt_reply", "2026-01-01T00:00:01Z", "done")
			tc.events(h.oma)
			if err := h.advance(r); err != nil {
				t.Fatal(err)
			}
			if r.State != RunFinished {
				t.Fatalf("run not finished: %+v", r)
			}
			if tc.failure == "" {
				if !r.Completed() || r.Output != "done" {
					t.Fatalf("run = %+v", r)
				}
			} else if r.Completed() || !strings.Contains(r.Failure, tc.failure) {
				t.Fatalf("failure = %q, want it to name %q", r.Failure, tc.failure)
			}
		})
	}
}

func TestEventsRescheduledIsNotTerminal(t *testing.T) {
	h, r := startOnLog(t, 100)
	h.oma.add("sess_1", "evt_resched", "session.status_rescheduled", "2026-01-01T00:00:01Z", nil)
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunSubmitted {
		t.Fatalf("rescheduled ended the run: %+v", r)
	}
}

func TestEventsMapToTaskMessages(t *testing.T) {
	h, r := startOnLog(t, 100)
	h.oma.add("sess_1", "toolu_1", "agent.tool_use", "2026-01-01T00:00:01Z", map[string]any{"name": "bash", "input": map[string]any{"command": "ls"}})
	h.oma.add("sess_1", "evt_2", "agent.tool_result", "2026-01-01T00:00:02Z", map[string]any{"tool_use_id": "toolu_1", "content": []map[string]string{{"type": "text", "text": "README.md"}}})
	h.oma.add("sess_1", "evt_3", "span.model_request_end", "2026-01-01T00:00:03Z", nil)
	h.oma.message("sess_1", "evt_4", "2026-01-01T00:00:04Z", "listed")
	h.oma.idle("sess_1", "evt_5", "2026-01-01T00:00:05Z", "end_turn")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	want := []Message{
		{Seq: 1, Type: "tool_use", CallID: "toolu_1", Tool: "bash", Input: map[string]any{"command": "ls"}, IdempotencyKey: "oma:toolu_1"},
		{Seq: 2, Type: "tool_result", CallID: "toolu_1", Output: "README.md", IdempotencyKey: "oma:evt_2"},
		{Seq: 3, Type: "text", Content: "listed", IdempotencyKey: "oma:evt_4"},
	}
	if fmt.Sprint(h.messages) != fmt.Sprint(want) {
		t.Fatalf("messages = %+v\nwant %+v", h.messages, want)
	}
}

func TestDeletedSessionFinishesRun(t *testing.T) {
	h, r := startOnLog(t, 100)
	h.oma.mu.Lock()
	delete(h.oma.sessions, "sess_1")
	h.oma.mu.Unlock()
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunFinished || !strings.Contains(r.Failure, "no longer exists") {
		t.Fatalf("run = %+v", r)
	}
}
