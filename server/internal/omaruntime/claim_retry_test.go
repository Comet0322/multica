package omaruntime

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// fastRetries shortens the planning retry and lease intervals of a test.
func fastRetries(t *testing.T) {
	t.Helper()
	base, max, lease := planRetryBase, planRetryMax, prepareLeaseEvery
	planRetryBase, planRetryMax, prepareLeaseEvery = 5*time.Millisecond, 20*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { planRetryBase, planRetryMax, prepareLeaseEvery = base, max, lease })
}

func claimedTask(multica *fakeMultica) {
	multica.issueKey = "mat_task_task-1"
	multica.enqueue(bridgeTask("task-1", `{"oma_agent_id":"agent_1"}`))
}

// An answer that may pass must not fail the task: it stays claimed and its
// planning is retried until it works.
func TestBridgeKeepsATaskWhosePlanningHitATemporaryError(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fault int
	}{
		{"server error", http.StatusServiceUnavailable},
		{"rate limit", http.StatusTooManyRequests},
		{"request timeout", http.StatusRequestTimeout},
		{"connection dropped", dropConnection},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastRetries(t)
			oma, omaURL := environmentOMA(t)
			multica, multicaURL := newFakeMultica(t)
			claimedTask(multica)
			multica.issueFaults, multica.issueFault = 2, tc.fault
			startBridge(t, multicaURL.URL, omaURL, &memJournal{})

			eventually(t, "the session", func() bool { return oma.session("sess_1") != nil })
			multica.mu.Lock()
			reads := multica.issueReads
			multica.mu.Unlock()
			if reads != 3 {
				t.Fatalf("issue reads = %d, want the two failures and a success", reads)
			}
			if fail := multica.called("POST /api/daemon/tasks/task-1/fail"); len(fail) != 0 {
				t.Fatalf("the task was failed: %v", fail)
			}
			if got := multica.taskStatus("task-1"); got != "running" {
				t.Fatalf("task status = %q", got)
			}
		})
	}
}

// An answer that would come out the same again fails the task at once.
func TestBridgeRefusesATaskWhosePlanningHitAFinalError(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			fastRetries(t)
			oma, omaURL := environmentOMA(t)
			multica, multicaURL := newFakeMultica(t)
			claimedTask(multica)
			multica.issueFaults, multica.issueFault = 100, status
			startBridge(t, multicaURL.URL, omaURL, &memJournal{})

			eventually(t, "the failure", func() bool { return multica.taskStatus("task-1") == "failed" })
			multica.mu.Lock()
			reads := multica.issueReads
			multica.mu.Unlock()
			if reads != 1 {
				t.Fatalf("issue reads = %d; a final error must not be retried", reads)
			}
			if len(oma.creates) != 0 {
				t.Fatal("a session was created for a refused task")
			}
		})
	}
}

// Retrying has an end: the run's own deadline, counted from the claim. The
// task then fails with what kept failing it.
func TestBridgeFailsAKeptTaskAtTheRunDeadline(t *testing.T) {
	fastRetries(t)
	oma, omaURL := environmentOMA(t)
	multica, multicaURL := newFakeMultica(t)
	claimedTask(multica)
	multica.issueFaults, multica.issueFault = 1<<30, http.StatusServiceUnavailable
	startBridge(t, multicaURL.URL, omaURL, &memJournal{}, func(c *BridgeConfig) { c.Sessions.RunTimeout = time.Second })

	eventually(t, "the failure", func() bool { return multica.taskStatus("task-1") == "failed" })
	fail := multica.called("POST /api/daemon/tasks/task-1/fail")
	message, _ := fail[0]["error"].(string)
	if len(fail) != 1 || !strings.Contains(message, "deadline") || !strings.Contains(message, "HTTP 503") {
		t.Fatalf("fail = %v", fail)
	}
	if len(oma.creates) != 0 {
		t.Fatal("a session was created for a task that never planned")
	}
}

// A kept task is still being prepared, as far as Multica is concerned, or its
// dispatch timeout would fail it.
func TestBridgeExtendsThePrepareLeaseOfAKeptTask(t *testing.T) {
	fastRetries(t)
	_, omaURL := environmentOMA(t)
	multica, multicaURL := newFakeMultica(t)
	claimedTask(multica)
	multica.issueFaults, multica.issueFault = 1<<30, http.StatusServiceUnavailable
	startBridge(t, multicaURL.URL, omaURL, &memJournal{})

	eventually(t, "lease extensions", func() bool {
		return len(multica.called("POST /api/daemon/runtimes/"+testRuntime+"/tasks/task-1/prepare-lease")) >= 2
	})
	if multica.taskStatus("task-1") != "dispatched" {
		t.Fatalf("task status = %q; a kept task stays dispatched", multica.taskStatus("task-1"))
	}
}

// A kept task counts against the runtime's capacity: planning that keeps
// failing must not pile up claims.
func TestBridgeClaimsNoMoreWhileATaskIsKept(t *testing.T) {
	fastRetries(t)
	_, omaURL := environmentOMA(t)
	multica, multicaURL := newFakeMultica(t)
	claimedTask(multica)
	multica.enqueue(bridgeTask("task-2", `{"oma_agent_id":"agent_1"}`))
	multica.issueFaults, multica.issueFault = 1<<30, http.StatusServiceUnavailable
	startBridge(t, multicaURL.URL, omaURL, &memJournal{}, func(c *BridgeConfig) { c.Conn.MaxConcurrency = 1 })

	eventually(t, "retries", func() bool {
		multica.mu.Lock()
		defer multica.mu.Unlock()
		return multica.issueReads >= 3
	})
	if got := multica.taskStatus("task-2"); got != "" {
		t.Fatalf("task-2 status = %q; it was claimed over capacity", got)
	}
}

// The 30 s step deadline is for calls, not for moving files: a transfer that
// outlasts it still ends with the task running, not failed.
func TestAttachmentTransferOutlivesTheStepDeadline(t *testing.T) {
	old := stepTimeout
	stepTimeout = 200 * time.Millisecond
	t.Cleanup(func() { stepTimeout = old })
	g := newAttRig(t)
	g.multica.attach("a1", "big.bin", "", []byte("payload"))
	g.multica.slowDownloads, g.multica.downloadDelay = 1, 700*time.Millisecond
	g.daemon.enqueue(bridgeTask("task-1", `{"oma_agent_id":"agent_1"}`))
	g.start(&memJournal{})

	eventually(t, "the session", func() bool { return g.sessions.session("sess_1") != nil })
	if got := g.daemon.taskStatus("task-1"); got == "failed" {
		t.Fatal("the task failed while its attachment was moving")
	}
	if resources := g.createdResources(0); len(resources) != 1 || resources[0]["mount_path"] != "/data/attachments/big.bin" {
		t.Fatalf("session resources = %v; the slow attachment was dropped", resources)
	}
	if beats := len(g.daemon.called("POST /api/daemon/heartbeat")); beats < 5 {
		t.Fatalf("heartbeats = %d; the runtime went quiet during the transfer", beats)
	}
}

// A transfer that overruns its own budget is a temporary failure too.
func TestAttachmentTransferOverrunningItsBudgetIsRetried(t *testing.T) {
	fastRetries(t)
	old := transferBudget
	transferBudget = 150 * time.Millisecond
	t.Cleanup(func() { transferBudget = old })
	g := newAttRig(t)
	g.multica.attach("a1", "big.bin", "", []byte("payload"))
	g.multica.slowDownloads, g.multica.downloadDelay = 1, 2*time.Second
	g.daemon.enqueue(bridgeTask("task-1", `{"oma_agent_id":"agent_1"}`))
	g.start(&memJournal{})

	eventually(t, "the session", func() bool { return g.sessions.session("sess_1") != nil })
	if got := g.daemon.taskStatus("task-1"); got == "failed" {
		t.Fatal("the task failed on a transfer that was only slow")
	}
	if resources := g.createdResources(0); len(resources) != 1 {
		t.Fatalf("session resources = %v", resources)
	}
}
