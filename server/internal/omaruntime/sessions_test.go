package omaruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCreateSendsThePlanAsOneRequest(t *testing.T) {
	h := setup(t)
	plan, err := BuildPlan(testTask("task-1", ""), Connection{BaseURL: h.url, APITicket: "k", EnvironmentID: testEnv, GitGatewayURL: "http://git-gw.internal/mcp", MaxConcurrency: 1},
		AgentConfig{OMAAgentID: testAgent},
		TaskContext{IssueTitle: "Fix it", VaultID: "vlt_issue", MulticaMCPURL: "http://multica.internal/api/mcp", Attachments: []UploadedFile{{FileID: "file_1", Filename: "log.txt"}}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := h.s.Start("task-1", plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if len(h.oma.creates) != 1 || len(h.oma.sends) != 0 {
		t.Fatalf("creates = %d, sends = %d", len(h.oma.creates), len(h.oma.sends))
	}
	raw, _ := json.Marshal(h.oma.creates[0])
	var got map[string]any
	json.Unmarshal(raw, &got)
	want := map[string]any{
		"agent": map[string]any{"type": "agent_with_overrides", "id": testAgent, "mcp_servers": []any{
			map[string]any{"type": "url", "name": "multica", "url": "http://multica.internal/api/mcp"},
			map[string]any{"type": "url", "name": "git", "url": "http://git-gw.internal/mcp"},
		}},
		"environment_id": testEnv,
		"title":          "Multica run task-1",
		"vault_ids":      []any{"vlt_issue"},
		"resources":      []any{map[string]any{"type": "file", "file_id": "file_1", "mount_path": "/data/attachments/log.txt"}},
		"initial_events": []any{map[string]any{"type": "user.message", "content": []any{map[string]any{"type": "text", "text": plan.Prompt}}}},
		"metadata": map[string]any{
			MetaTaskID: "task-1", MetaWorkspaceID: testWorkspace, MetaIssueID: "issue-1", MetaFingerprint: plan.Fingerprint,
		},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("create body\n got %v\nwant %v", got, want)
	}
	if strings.Contains(string(raw), "mat_") {
		t.Fatalf("the task token reached OMA: %s", raw)
	}
	if r.State != RunSubmitted || !r.Started || r.SessionID != "sess_1" {
		t.Fatalf("run = %+v", r)
	}
}

func TestCreateNamesAgentByIDWithoutMCPServers(t *testing.T) {
	h := setup(t)
	r := h.start("task-1", "")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if got := h.oma.creates[0]["agent"]; got != testAgent {
		t.Fatalf("agent = %v", got)
	}
}

func TestJournalHoldsNoTaskTicket(t *testing.T) {
	h := setup(t)
	r := h.start("task-1", "")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if raw, _ := h.journal.load(context.Background()); strings.Contains(string(raw), "mat_") || strings.Contains(string(raw), "oma-sealed-key") {
		t.Fatalf("journal holds a credential: %s", raw)
	}
}

func TestStartIsIdempotentPerTask(t *testing.T) {
	h := setup(t)
	first := h.start("task-1", "")
	if again := h.start("task-1", ""); again != first || len(h.s.Runs()) != 1 {
		t.Fatalf("second start made another run")
	}
	if _, err := h.s.Start("task-2", testPlan(t, "task-1", "")); err == nil {
		t.Fatal("a plan for another task was accepted")
	}
}

func TestRejectedCreationFinishesRun(t *testing.T) {
	h := setup(t)
	h.oma.createStatus = http.StatusBadRequest
	r := h.start("task-1", "")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunFinished || !strings.Contains(r.Failure, "rejected session creation") {
		t.Fatalf("run = %+v", r)
	}
}

func TestRateLimitedCreationHonoursRetryAfter(t *testing.T) {
	h := setup(t)
	h.oma.createStatus = http.StatusTooManyRequests
	r := h.start("task-1", "")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunPlanned {
		t.Fatalf("rate-limited run not left for retry: %+v", r)
	}
	if wait := time.Until(r.RetryAt); wait < 110*time.Second || wait > 120*time.Second {
		t.Fatalf("retry in %v, want about 120s", wait)
	}
	if err := h.advance(r); err != nil || len(h.oma.creates) != 1 {
		t.Fatalf("retried before Retry-After: err = %v, creates = %d", err, len(h.oma.creates))
	}
}

func TestAmbiguousCreationReattachesListedSession(t *testing.T) {
	h := setup(t)
	h.oma.loseCreates = 1
	r := h.start("task-1", "")
	if err := h.advance(r); err == nil {
		t.Fatal("expected the lost create to error")
	}
	h.restart()
	r = h.run("task-1")
	if r.State != RunCreating {
		t.Fatalf("lost create not journaled: %+v", r)
	}
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if len(h.oma.creates) != 1 || r.SessionID != "sess_1" || r.State != RunSubmitted || !r.Started {
		t.Fatalf("creates = %d, run = %+v", len(h.oma.creates), r)
	}
}

func TestAmbiguousCreationRetriesOnceWhenNotListed(t *testing.T) {
	h := setup(t)
	h.oma.createStatus = http.StatusBadGateway
	r := h.start("task-1", "")
	if err := h.advance(r); err == nil {
		t.Fatal("expected a create error")
	}
	h.oma.createStatus = 0
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if len(h.oma.creates) != 2 || r.State != RunSubmitted || !r.CreateRetried {
		t.Fatalf("creates = %d, run = %+v", len(h.oma.creates), r)
	}
}

func TestAmbiguousCreationFailsAfterOneRetry(t *testing.T) {
	h := setup(t)
	h.oma.createStatus = http.StatusBadGateway
	r := h.start("task-1", "")
	for range 3 {
		h.advance(r)
	}
	if len(h.oma.creates) != 2 || r.State != RunFinished || !strings.Contains(r.Failure, "not confirmed") {
		t.Fatalf("creates = %d, run = %+v", len(h.oma.creates), r)
	}
}

func TestAmbiguousCreationLookupRejectedFinishesRun(t *testing.T) {
	h := setup(t)
	h.oma.loseCreates = 1
	r := h.start("task-1", "")
	h.advance(r)
	h.oma.listStatus = http.StatusForbidden
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunFinished || len(h.oma.creates) != 1 {
		t.Fatalf("creates = %d, run = %+v", len(h.oma.creates), r)
	}
}

// priorSession leaves sess_prior as an earlier run of the same plan left it.
func (h *harness) priorSession(status string, mutate func(map[string]string)) {
	metadata := map[string]string{MetaFingerprint: testPlan(h.t, "earlier", "").Fingerprint}
	if mutate != nil {
		mutate(metadata)
	}
	h.oma.addSession("sess_prior", testAgent, testEnv, status, metadata)
	h.oma.add("sess_prior", "evt_old_user", "user.message", "2026-01-01T00:00:00Z", map[string]any{"content": []map[string]string{{"type": "text", "text": "earlier prompt"}}})
	h.oma.message("sess_prior", "evt_old_reply", "2026-01-01T00:00:00Z", "earlier reply")
	h.oma.idle("sess_prior", "evt_old_idle", "2026-01-01T00:00:00Z", "end_turn")
	h.oma.mu.Lock()
	h.oma.sessions["sess_prior"].statuses = []string{status}
	h.oma.mu.Unlock()
}

func TestFollowUpContinuesIdleSession(t *testing.T) {
	h := setup(t)
	h.priorSession("idle", nil)
	r := h.start("task-2", "sess_prior")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if len(h.oma.creates) != 0 || len(h.oma.sends) != 1 || h.oma.sends[0] != r.Plan.Prompt {
		t.Fatalf("creates = %d, sends = %v", len(h.oma.creates), h.oma.sends)
	}
	if r.SessionID != "sess_prior" || !r.Continued || !r.Started || r.State != RunSubmitted {
		t.Fatalf("run = %+v", r)
	}
	h.oma.message("sess_prior", "evt_new_reply", "2026-01-01T00:00:01Z", "new reply")
	h.oma.idle("sess_prior", "evt_new_idle", "2026-01-01T00:00:02Z", "end_turn")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if got := h.texts(); got != "new reply" || !r.Completed() {
		t.Fatalf("earlier run's events reported or run unfinished: messages = %s, run = %+v", got, r)
	}
}

func TestFollowUpStartsNewSessionWhenPriorDoesNotFit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*harness)
	}{
		{"running", func(h *harness) { h.priorSession("running", nil) }},
		{"missing", func(h *harness) {}},
		{"other fingerprint", func(h *harness) {
			h.priorSession("idle", func(m map[string]string) { m[MetaFingerprint] = "other" })
		}},
		{"no fingerprint", func(h *harness) {
			h.priorSession("idle", func(m map[string]string) { delete(m, MetaFingerprint) })
		}},
		{"other agent", func(h *harness) {
			h.priorSession("idle", nil)
			h.oma.sessions["sess_prior"].agent = "agent_other"
		}},
		{"other environment", func(h *harness) {
			h.priorSession("idle", nil)
			h.oma.sessions["sess_prior"].env = "env_other"
		}},
		{"used by another run", func(h *harness) {
			h.priorSession("idle", nil)
			other := h.start("task-other", "")
			other.SessionID = "sess_prior"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := setup(t)
			tc.setup(h)
			r := h.start("task-2", "sess_prior")
			if err := h.advance(r); err != nil {
				t.Fatal(err)
			}
			if len(h.oma.sends) != 0 || r.SessionID == "sess_prior" || r.Continued || r.State != RunSubmitted {
				t.Fatalf("sends = %v, run = %+v", h.oma.sends, r)
			}
		})
	}
}

func TestRejectedFollowUpStartsNewSession(t *testing.T) {
	h := setup(t)
	h.priorSession("idle", nil)
	h.oma.sendStatus = http.StatusConflict
	r := h.start("task-2", "sess_prior")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunPlanned || r.SessionID != "" {
		t.Fatalf("run = %+v", r)
	}
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if len(h.oma.creates) != 1 || r.SessionID == "sess_prior" || r.State != RunSubmitted {
		t.Fatalf("creates = %d, run = %+v", len(h.oma.creates), r)
	}
}

func TestUnconfirmedSubmissionIsNeverResent(t *testing.T) {
	h := setup(t)
	h.priorSession("idle", nil)
	h.oma.sendStatus = http.StatusBadGateway
	r := h.start("task-2", "sess_prior")
	if err := h.advance(r); err == nil {
		t.Fatal("expected the unconfirmed send to error")
	}
	h.restart()
	r = h.run("task-2")
	if r.State != RunSubmitting {
		t.Fatalf("run = %+v", r)
	}
	if err := h.advance(r); err == nil || !strings.Contains(err.Error(), "not yet confirmed") {
		t.Fatalf("err = %v", err)
	}
	if len(h.oma.sends) != 1 {
		t.Fatalf("prompt resent: %d sends", len(h.oma.sends))
	}
	// The send did arrive: the prompt shows up in the history.
	h.oma.add("sess_prior", "evt_user", "user.message", "2026-01-01T00:00:01Z", map[string]any{"content": []map[string]string{{"type": "text", "text": r.Plan.Prompt}}})
	h.oma.message("sess_prior", "evt_reply", "2026-01-01T00:00:02Z", "reply")
	h.oma.idle("sess_prior", "evt_idle", "2026-01-01T00:00:03Z", "end_turn")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if !r.Completed() || h.texts() != "reply" {
		t.Fatalf("messages = %s, run = %+v", h.texts(), r)
	}
}

func TestUnconfirmedSubmissionTimesOut(t *testing.T) {
	h := setup(t)
	h.priorSession("idle", nil)
	h.oma.sendStatus = http.StatusBadGateway
	r := h.start("task-2", "sess_prior")
	h.advance(r)
	r.SubmissionDeadline = time.Now().Add(-time.Second)
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunFinished || !strings.Contains(r.Failure, "deadline") {
		t.Fatalf("run = %+v", r)
	}
	if cleanup, _ := h.s.Pending(); cleanup != 0 || h.oma.interrupts != 0 {
		// sess_prior is idle: nothing to interrupt.
		t.Fatalf("cleanup = %d, interrupts = %d", cleanup, h.oma.interrupts)
	}
}

func TestRunDeadlineStopsSession(t *testing.T) {
	fastCancelPolling(t, time.Second)
	h, r := startOnLog(t, 100)
	r.Deadline = time.Now().Add(-time.Second)
	h.oma.mu.Lock()
	h.oma.sessions["sess_1"].statuses = []string{"running", "idle"}
	h.oma.mu.Unlock()
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunFinished || !strings.Contains(r.Failure, "deadline") || h.oma.interrupts != 1 {
		t.Fatalf("interrupts = %d, run = %+v", h.oma.interrupts, r)
	}
}

func TestCancelDropsRunAndInterruptsSession(t *testing.T) {
	fastCancelPolling(t, time.Second)
	h, r := startOnLog(t, 100)
	h.oma.mu.Lock()
	h.oma.sessions["sess_1"].statuses = []string{"running", "running", "idle"}
	h.oma.mu.Unlock()
	if err := h.s.Cancel(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if cleanup, _ := h.s.Pending(); h.oma.interrupts != 1 || cleanup != 0 || len(h.s.Runs()) != 0 {
		t.Fatalf("interrupts = %d, cleanup = %d, runs = %d", h.oma.interrupts, cleanup, len(h.s.Runs()))
	}
	h.assertNeverArchivedOrDeleted()
}

func TestFailedInterruptStaysQueuedForRetry(t *testing.T) {
	fastCancelPolling(t, time.Second)
	h, r := startOnLog(t, 100)
	h.oma.interruptStatus = http.StatusServiceUnavailable
	if err := h.s.Cancel(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	h.restart()
	if cleanup, _ := h.s.Pending(); cleanup != 1 || len(h.s.Runs()) != 0 {
		t.Fatalf("failed interrupt was not kept for retry: cleanup = %d", cleanup)
	}
	h.oma.interruptStatus = 0
	h.oma.mu.Lock()
	h.oma.sessions["sess_1"].statuses = []string{"running", "idle"}
	h.oma.mu.Unlock()
	if err := h.s.Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if cleanup, _ := h.s.Pending(); cleanup != 0 || h.oma.interrupts != 2 {
		t.Fatalf("retry did not interrupt and confirm: cleanup = %d, interrupts = %d", cleanup, h.oma.interrupts)
	}
}

func TestCleanupContinuesPastFailingEntry(t *testing.T) {
	fastCancelPolling(t, time.Second)
	h := setup(t)
	h.oma.addSession("sess_1", testAgent, testEnv, "running", nil).statuses = []string{"running", "idle"}
	h.s.j.Cleanup = []CleanupEntry{{SessionID: "sess_down_1"}, {SessionID: "sess_1"}, {SessionID: "sess_down_2"}}
	h.oma.mu.Lock()
	h.oma.sessions["sess_down_1"] = &fakeSession{id: "sess_down_1", statuses: []string{"running"}}
	h.oma.sessions["sess_down_2"] = &fakeSession{id: "sess_down_2", statuses: []string{"running"}}
	h.oma.mu.Unlock()
	fastCancelPolling(t, 20*time.Millisecond)
	// The two sessions that stay running are settling, not failing: no error,
	// and the entries after them are still handled.
	if err := h.s.Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.restart()
	var ids []string
	for _, e := range h.s.j.Cleanup {
		ids = append(ids, e.SessionID)
	}
	if got := strings.Join(ids, ","); got != "sess_down_1,sess_down_2" {
		t.Fatalf("persisted cleanup = %s", got)
	}
}

func TestUnresolvedCreateSurvivesRejectedLookup(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			fastCancelPolling(t, time.Second)
			h := setup(t)
			h.oma.loseCreates = 1
			r := h.start("task-1", "")
			if err := h.advance(r); err == nil {
				t.Fatal("expected the lost create to error")
			}
			h.oma.listStatus = status
			if err := h.s.Cancel(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			if _, unresolved := h.s.Pending(); unresolved != 1 || len(h.s.Runs()) != 0 {
				t.Fatalf("unresolved = %d, runs = %d", unresolved, len(h.s.Runs()))
			}
			err := h.s.Cleanup(context.Background())
			if err == nil {
				t.Fatal("lookup error was not surfaced")
			}
			unauthorized := status == http.StatusUnauthorized || status == http.StatusForbidden
			if errors.Is(err, ErrCleanupUnauthorized) != unauthorized {
				t.Fatalf("cleanup error = %v", err)
			}
			h.restart()
			if _, unresolved := h.s.Pending(); unresolved != 1 {
				t.Fatal("rejected lookup erased the persisted entry")
			}
			h.oma.listStatus = 0
			h.oma.mu.Lock()
			h.oma.sessions["sess_1"].statuses = []string{"running", "idle"}
			h.oma.mu.Unlock()
			if err := h.s.Cleanup(context.Background()); err != nil {
				t.Fatal(err)
			}
			if cleanup, unresolved := h.s.Pending(); cleanup != 0 || unresolved != 0 || h.oma.interrupts != 1 || len(h.oma.creates) != 1 {
				t.Fatalf("cleanup = %d, unresolved = %d, interrupts = %d, creates = %d", cleanup, unresolved, h.oma.interrupts, len(h.oma.creates))
			}
		})
	}
}

func TestCleanupReportsUnauthorizedKey(t *testing.T) {
	h := setup(t)
	h.s.j.Cleanup = []CleanupEntry{{SessionID: "sess_1"}}
	h.oma.addSession("sess_1", testAgent, testEnv, "running", nil)
	h.s.client.ticket = "revoked"
	srv := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	h.s.client.base = startServer(t, srv)
	if err := h.s.Cleanup(context.Background()); !errors.Is(err, ErrCleanupUnauthorized) {
		t.Fatalf("err = %v", err)
	}
	if cleanup, _ := h.s.Pending(); cleanup != 1 {
		t.Fatal("cleanup entry dropped")
	}
}

func (h *harness) assertNeverArchivedOrDeleted() {
	h.t.Helper()
	h.oma.mu.Lock()
	defer h.oma.mu.Unlock()
	for _, p := range h.oma.paths {
		if strings.HasPrefix(p, http.MethodDelete) || strings.HasSuffix(p, "/archive") {
			h.t.Fatalf("cancellation must not archive or delete the session: %s", p)
		}
	}
}

func TestCancelSessionStates(t *testing.T) {
	for _, tc := range []struct {
		name       string
		statuses   []string
		interrupt  int
		wait       time.Duration
		ok         bool
		interrupts int
	}{
		{"waits for idle", []string{"running", "running", "idle"}, 0, time.Second, true, 1},
		{"terminated counts as stopped", []string{"running", "terminated"}, 0, time.Second, true, 1},
		{"gives up while running", []string{"running"}, 0, 20 * time.Millisecond, false, 1},
		{"missing session is done", []string{"running"}, http.StatusNotFound, time.Second, true, 1},
		{"idle session is not interrupted", []string{"idle"}, http.StatusBadRequest, time.Second, true, 0},
		{"terminated session is not interrupted", []string{"terminated"}, http.StatusBadRequest, time.Second, true, 0},
		{"refused interrupt then idle", []string{"running", "idle"}, http.StatusConflict, 20 * time.Millisecond, true, 1},
		{"refused interrupt still running", []string{"running"}, http.StatusConflict, 20 * time.Millisecond, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastCancelPolling(t, tc.wait)
			h := setup(t)
			h.oma.addSession("sess_1", testAgent, testEnv, "", nil).statuses = tc.statuses
			h.oma.interruptStatus = tc.interrupt
			_, err := h.s.Client().CancelSession(context.Background(), "sess_1")
			if (err == nil) != tc.ok || h.oma.interrupts != tc.interrupts {
				t.Fatalf("err = %v, interrupts = %d", err, h.oma.interrupts)
			}
			h.assertNeverArchivedOrDeleted()
		})
	}
}

func TestDecodeJournalRejectsInconsistentRuns(t *testing.T) {
	for name, raw := range map[string]string{
		"duplicate task":        `{"runs":[{"task_id":"a","state":"planned"},{"task_id":"a","state":"planned"}]}`,
		"no task":               `{"runs":[{"state":"planned"}]}`,
		"unknown state":         `{"runs":[{"task_id":"a","state":"sending"}]}`,
		"submitted, no session": `{"runs":[{"task_id":"a","state":"submitted"}]}`,
	} {
		if _, err := DecodeJournal([]byte(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if j, err := DecodeJournal(nil); err != nil || len(j.Runs) != 0 {
		t.Fatalf("empty journal: %v", err)
	}
}

func TestDoneDropsTheRunAfterARestart(t *testing.T) {
	h := setup(t)
	before := h.start("task-1", "")
	h.restart()
	if err := h.s.Done(before); err != nil {
		t.Fatal(err)
	}
	h.restart()
	if len(h.s.Runs()) != 0 {
		t.Fatal("the run read before the restart was not dropped")
	}
}

func fastSettleWindow(t *testing.T, window time.Duration) {
	t.Helper()
	old := cancelSettleWindow
	cancelSettleWindow = window
	t.Cleanup(func() { cancelSettleWindow = old })
}

func TestSettlingSessionIsInterruptedAgainOnlyAfterTheWindow(t *testing.T) {
	fastCancelPolling(t, 10*time.Millisecond)
	fastSettleWindow(t, 150*time.Millisecond)
	h, r := startOnLog(t, 100) // the session never turns idle
	if err := h.s.Cancel(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	tick := func() {
		t.Helper()
		if err := h.s.Cleanup(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for range 5 {
		tick()
	}
	if got := h.interrupts(); got != 1 {
		t.Fatalf("interrupts inside the window = %d, want 1", got)
	}
	time.Sleep(160 * time.Millisecond)
	tick()
	if got := h.interrupts(); got != 2 {
		t.Fatalf("interrupts after the window = %d, want 2", got)
	}
	// The second window is twice as long.
	time.Sleep(160 * time.Millisecond)
	tick()
	if got := h.interrupts(); got != 2 {
		t.Fatalf("interrupts inside the backed-off window = %d, want 2", got)
	}
	time.Sleep(150 * time.Millisecond)
	tick()
	if got := h.interrupts(); got != 3 {
		t.Fatalf("interrupts after the backed-off window = %d, want 3", got)
	}
}

func TestRestartWhileSettlingDoesNotInterruptAgain(t *testing.T) {
	fastCancelPolling(t, 10*time.Millisecond)
	fastSettleWindow(t, time.Minute)
	h, r := startOnLog(t, 100)
	if err := h.s.Cancel(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	h.restart()
	if cleanup, _ := h.s.Pending(); cleanup != 1 || h.s.j.Cleanup[0].InterruptedAt.IsZero() {
		t.Fatalf("accepted interrupt was not journaled: %+v", h.s.j.Cleanup)
	}
	if err := h.s.Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if cleanup, _ := h.s.Pending(); cleanup != 1 || h.interrupts() != 1 {
		t.Fatalf("cleanup = %d, interrupts = %d", cleanup, h.interrupts())
	}
	h.oma.mu.Lock()
	h.oma.sessions["sess_1"].statuses = []string{"idle"}
	h.oma.mu.Unlock()
	if err := h.s.Cleanup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if cleanup, _ := h.s.Pending(); cleanup != 0 || h.interrupts() != 1 {
		t.Fatalf("cleanup = %d, interrupts = %d", cleanup, h.interrupts())
	}
}

func TestRefusedInterruptIsRetriedEveryTick(t *testing.T) {
	fastCancelPolling(t, 10*time.Millisecond)
	fastSettleWindow(t, time.Minute)
	for name, status := range map[string]int{"refused": http.StatusConflict, "unavailable": http.StatusServiceUnavailable} {
		t.Run(name, func(t *testing.T) {
			h, r := startOnLog(t, 100)
			h.oma.interruptStatus = status
			if err := h.s.Cancel(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			if err := h.s.Cleanup(context.Background()); err == nil {
				t.Fatal("refused interrupt was not surfaced")
			}
			if got := h.interrupts(); got != 2 {
				t.Fatalf("interrupts = %d, want one per tick", got)
			}
			if e := h.s.j.Cleanup[0]; !e.InterruptedAt.IsZero() || e.Interrupts != 0 {
				t.Fatalf("an interrupt OMA refused was recorded as accepted: %+v", e)
			}
		})
	}
}

func TestDecodeJournalReadsBareCleanupSessionIDs(t *testing.T) {
	j, err := DecodeJournal([]byte(`{"cleanup":["sess_1",{"session_id":"sess_2","interrupted_at":"2026-12-04T03:48:01Z","interrupts":1}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Cleanup) != 2 || j.Cleanup[0].SessionID != "sess_1" || j.Cleanup[1].Interrupts != 1 || j.Cleanup[1].InterruptedAt.IsZero() {
		t.Fatalf("cleanup = %+v", j.Cleanup)
	}
}
