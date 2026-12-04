package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// cleanupOMA is an OMA that has no session of the journal's, so cancelling
// one counts as done at once, and can hold the session lookup to keep a
// cleanup in flight.
type cleanupOMA struct {
	*httptest.Server
	lookups atomic.Int32
	entered chan struct{}
	gate    chan struct{}
}

func newCleanupOMA(t *testing.T, gated bool) *cleanupOMA {
	t.Helper()
	o := &cleanupOMA{entered: make(chan struct{}, 8)}
	if gated {
		o.gate = make(chan struct{})
	}
	o.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+omaTestKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/v1/environments/env_ok":
			w.Write([]byte(`{"id":"env_ok"}`))
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/"):
			o.lookups.Add(1)
			if o.gate != nil {
				o.entered <- struct{}{}
				select {
				case <-o.gate:
				case <-r.Context().Done():
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(o.Close)
	return o
}

// stoppedOMAWithJournal connects the workspace to oma, stops the connection
// and leaves journal in it.
func stoppedOMAWithJournal(t *testing.T, oma *cleanupOMA, journal string) {
	t.Helper()
	omaConnectionFixture(t)
	saveOMA(t, omaBody(oma.URL+"/v1")).Want(200)
	testutil.Call(t, testHandler.StopOMAConnection, vcsHandlerRequest("POST", "/open-managed-agents/stop", nil, "")).Want(200)
	setOMAJournal(t, journal)
}

func setOMAJournal(t *testing.T, journal string) {
	t.Helper()
	sealed := ""
	if journal != "" {
		var err error
		if sealed, err = testHandler.sealVCSSecret(journal); err != nil {
			t.Fatal(err)
		}
	}
	dbfx.Exec(t, `UPDATE cloud_agent_connection SET journal_encrypted=$1 WHERE provider='open_managed_agents' AND workspace_id=$2`, sealed, testWorkspaceID)
}

func omaJournal(t *testing.T) string {
	t.Helper()
	raw, err := testHandler.loadOMAJournal(context.Background(), testWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A bridge that Resume started owns the journal. A cleanup that began on the
// stopped connection must find it resumed and touch nothing, not fail its
// runs, cancel its sessions and empty its journal.
func TestOMACleanupLeavesAResumedConnectionsJournalAlone(t *testing.T) {
	oma := newCleanupOMA(t, false)
	stoppedOMAWithJournal(t, oma, `{"cleanup":["sess_old"]}`)
	testutil.Call(t, testHandler.ResumeOMAConnection, vcsHandlerRequest("POST", "/open-managed-agents/resume", nil, "")).Want(200)
	live := `{"runs":[{"task_id":"` + dbid.NewV7().String() + `","state":"submitted","session_id":"sess_live","plan":{},"deadline":"2999-01-01T00:00:00Z"}]}`
	setOMAJournal(t, live)

	if err := testHandler.cleanupOMAJournal(context.Background(), testWorkspaceID); !errors.Is(err, errOMAConnectionActive) {
		t.Fatalf("cleanup of a resumed connection = %v", err)
	}
	if got := omaJournal(t); got != live {
		t.Fatalf("the live bridge's journal was changed: %s", got)
	}
	if n := oma.lookups.Load(); n != 0 {
		t.Fatalf("cleanup looked up %d OMA sessions of a live connection", n)
	}
}

// A Resume that arrives while a cleanup is in flight waits for it, so the
// bridge it starts reads a journal that was cleaned whole, never one being
// emptied under it.
func TestOMAResumeWaitsForACleanupInFlight(t *testing.T) {
	oma := newCleanupOMA(t, true)
	stoppedOMAWithJournal(t, oma, `{"cleanup":["sess_old"]}`)

	cleaned := make(chan error, 1)
	go func() { cleaned <- testHandler.cleanupOMAJournal(context.Background(), testWorkspaceID) }()
	select {
	case <-oma.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("cleanup never reached OMA")
	}
	resumed := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		testHandler.ResumeOMAConnection(w, vcsHandlerRequest("POST", "/open-managed-agents/resume", nil, ""))
		resumed <- w.Code
	}()
	select {
	case code := <-resumed:
		t.Fatalf("Resume answered %d while a cleanup was in flight", code)
	case <-time.After(300 * time.Millisecond):
	}
	var enabled bool
	dbfx.QueryRow(t, `SELECT enabled FROM cloud_agent_connection WHERE provider='open_managed_agents' AND workspace_id=$1`, testWorkspaceID).Scan(&enabled)
	if enabled {
		t.Fatal("the connection was resumed under a cleanup in flight")
	}

	close(oma.gate)
	if err := <-cleaned; err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if code := <-resumed; code != 200 {
		t.Fatalf("Resume = %d", code)
	}
	if got := omaJournal(t); got != "" {
		t.Fatalf("journal after the cleanup = %s, want it emptied before the resume", got)
	}
}

// Workspace deletion leaves a connection with tasks running alone: it is not
// stopped, and its tasks are not failed, until they end.
func TestOMAWorkspaceDeletionWaitsForActiveTasks(t *testing.T) {
	oma := newCleanupOMA(t, false)
	stoppedOMAWithJournal(t, oma, "")
	testutil.Call(t, testHandler.ResumeOMAConnection, vcsHandlerRequest("POST", "/open-managed-agents/resume", nil, "")).Want(200)
	runtimeID, code := registerOMABridge(t, savedOMA(t).MulticaTicket)
	if code != 200 {
		t.Fatalf("bridge registration = %d", code)
	}
	agentID := dbfx.Agent(t, "OMA deletion agent", runtimeID, testutil.Cols{"runtime_config": testutil.Raw(`'{"oma_agent_id":"agent_ok"}'::jsonb`)})
	taskID := dbfx.Task(t, agentID, testutil.Cols{"runtime_id": runtimeID, "status": "running"})

	if err := testHandler.prepareOMAWorkspaceDeletion(context.Background(), testWorkspaceID); !errors.Is(err, errOMATasksActive) {
		t.Fatalf("prepare with a task running = %v", err)
	}
	var enabled bool
	var status string
	dbfx.QueryRow(t, `SELECT enabled FROM cloud_agent_connection WHERE provider='open_managed_agents' AND workspace_id=$1`, testWorkspaceID).Scan(&enabled)
	dbfx.QueryRow(t, `SELECT status FROM agent_task_queue WHERE id=$1`, taskID).Scan(&status)
	if !enabled || status != "running" {
		t.Fatalf("a refused deletion changed the connection (enabled=%v) or its task (%s)", enabled, status)
	}

	dbfx.Exec(t, `UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE id=$1`, taskID)
	setOMAJournal(t, `{"cleanup":["sess_old"]}`)
	if err := testHandler.prepareOMAWorkspaceDeletion(context.Background(), testWorkspaceID); err != nil {
		t.Fatalf("prepare once the task ended: %v", err)
	}
	dbfx.QueryRow(t, `SELECT enabled FROM cloud_agent_connection WHERE provider='open_managed_agents' AND workspace_id=$1`, testWorkspaceID).Scan(&enabled)
	if enabled || omaJournal(t) != "" {
		t.Fatalf("deletion preparation left the connection enabled=%v or its journal %q", enabled, omaJournal(t))
	}
}

// A connection whose owner stopped being an admin is retired though still
// enabled: its journal is cleaned, as the supervisor's sweep expects.
func TestOMACleanupStillCleansAConnectionWhoseOwnerLeft(t *testing.T) {
	oma := newCleanupOMA(t, false)
	stoppedOMAWithJournal(t, oma, "")
	testutil.Call(t, testHandler.ResumeOMAConnection, vcsHandlerRequest("POST", "/open-managed-agents/resume", nil, "")).Want(200)
	dbfx.Exec(t, `UPDATE cloud_agent_connection SET owner_id=gen_random_uuid() WHERE provider='open_managed_agents' AND workspace_id=$1`, testWorkspaceID)
	setOMAJournal(t, `{"cleanup":["sess_old"]}`)

	if err := testHandler.cleanupOMAJournal(context.Background(), testWorkspaceID); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if got := omaJournal(t); got != "" {
		t.Fatalf("journal = %s", got)
	}
}
