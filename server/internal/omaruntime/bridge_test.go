package omaruntime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testRuntime = "rt-1"

// fakeMultica serves the daemon API a bridge uses and records the calls.
type fakeMultica struct {
	mu       sync.Mutex
	queue    []ClaimedTask
	status   map[string]string
	calls    []string
	bodies   map[string][]map[string]any
	issueKey string
	// claimCaps is the X-Client-Capabilities of each claim.
	claimCaps []string
	// issueFaults of the next issue reads fail first, each with issueFault: an
	// HTTP status, or dropConnection for a connection closed without an answer.
	issueFaults, issueFault int
	issueReads              int
}

// dropConnection is an issueFault that closes the connection unanswered.
const dropConnection = -1

func newFakeMultica(t *testing.T) (*fakeMultica, *httptest.Server) {
	f := &fakeMultica{status: map[string]string{}, bodies: map[string][]map[string]any{}}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	return f, s
}

func (f *fakeMultica) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	f.bodies[r.URL.Path] = append(f.bodies[r.URL.Path], body)
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.URL.Path == "/api/daemon/register":
		json.NewEncoder(w).Encode(map[string]any{"runtimes": []map[string]string{{"id": testRuntime, "provider": Provider}}})
	case r.URL.Path == "/api/daemon/heartbeat":
		w.Write([]byte(`{}`))
	case r.URL.Path == "/api/daemon/runtimes/"+testRuntime+"/tasks/claim":
		f.claimCaps = append(f.claimCaps, r.Header.Get("X-Client-Capabilities"))
		var task *ClaimedTask
		if len(f.queue) > 0 {
			task = &f.queue[0]
			f.queue = f.queue[1:]
			f.status[task.ID] = "dispatched"
		}
		json.NewEncoder(w).Encode(map[string]any{"task": task})
	case r.URL.Path == "/api/task-context":
		if !f.authorized(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"requester": map[string]string{"id": "user-7"}})
	case len(parts) == 3 && parts[1] == "issues":
		f.issueReads++
		if f.issueFaults > 0 {
			f.issueFaults--
			if f.issueFault == dropConnection {
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
				return
			}
			w.WriteHeader(f.issueFault)
			return
		}
		if !f.authorized(r) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"title": "Fix the build", "description": "It is red."})
	case len(parts) == 7 && parts[2] == "runtimes" && parts[6] == "prepare-lease":
		w.Write([]byte(`{}`))
	case len(parts) == 5 && parts[2] == "tasks":
		id, action := parts[3], parts[4]
		switch action {
		case "status":
			json.NewEncoder(w).Encode(map[string]string{"status": f.status[id]})
			return
		case "upload-intents":
			w.Write([]byte(`[]`))
			return
		case "start":
			f.status[id] = "running"
		case "complete":
			f.status[id] = "completed"
		case "fail":
			f.status[id] = "failed"
		}
		w.Write([]byte(`{}`))
	default:
		http.NotFound(w, r)
	}
}

// authorized accepts the one key a test names, or any task token when none.
func (f *fakeMultica) authorized(r *http.Request) bool {
	got := r.Header.Get("Authorization")
	if f.issueKey == "" {
		return strings.HasPrefix(got, "Bearer mat_")
	}
	return got == "Bearer "+f.issueKey
}

func (f *fakeMultica) called(call string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[strings.TrimPrefix(call, "POST ")]
}

func (f *fakeMultica) taskStatus(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status[id]
}

func (f *fakeMultica) enqueue(t ClaimedTask) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, t)
}

func bridgeTask(id string, runtimeConfig string) ClaimedTask {
	t := testTask(id, "")
	t.RuntimeID = testRuntime
	t.Agent.RuntimeConfig = json.RawMessage(runtimeConfig)
	return t
}

func startBridge(t *testing.T, multicaURL, omaURL string, journal *memJournal, mutate ...func(*BridgeConfig)) {
	t.Helper()
	b := newTestBridge(t, multicaURL, omaURL, journal, mutate...)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("bridge stopped with %v", err)
		}
	})
}

func newTestBridge(t *testing.T, multicaURL, omaURL string, journal *memJournal, mutate ...func(*BridgeConfig)) *Bridge {
	t.Helper()
	cfg := BridgeConfig{
		WorkspaceID: testWorkspace, DaemonID: "oma-managed-" + testWorkspace, MulticaURL: multicaURL, MulticaTicket: "mdt_bridge",
		Conn: testConnection(omaURL), LoadJournal: journal.load, SaveJournal: journal.store, PollInterval: 5 * time.Millisecond,
	}
	for _, m := range mutate {
		m(&cfg)
	}
	b, err := NewBridge(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// environmentOMA answers the environment lookup a bridge makes on start and
// passes everything else to the fake sessions API.
func environmentOMA(t *testing.T) (*fakeOMA, string) {
	f, _ := newFakeOMA(t)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/environments/"+testEnv {
			json.NewEncoder(w).Encode(map[string]string{"id": testEnv})
			return
		}
		f.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return f, s.URL
}

func TestBridgeRunsAnIssueTaskToCompletion(t *testing.T) {
	oma, omaURL := environmentOMA(t)
	multica, multicaURL := newFakeMultica(t)
	multica.issueKey = "mat_task_task-1"
	multica.enqueue(bridgeTask("task-1", `{"oma_agent_id":"agent_1"}`))
	startBridge(t, multicaURL.URL, omaURL, &memJournal{})

	eventually(t, "the session", func() bool { return oma.session("sess_1") != nil })
	oma.message("sess_1", "evt_1", "2026-01-01T00:00:01Z", "fixed")
	oma.idle("sess_1", "evt_2", "2026-01-01T00:00:02Z", "end_turn")
	eventually(t, "completion", func() bool { return multica.taskStatus("task-1") == "completed" })

	complete := multica.called("POST /api/daemon/tasks/task-1/complete")
	if len(complete) != 1 || complete[0]["output"] != "fixed" || complete[0]["session_id"] != "sess_1" {
		t.Fatalf("complete = %v", complete)
	}
	if len(multica.called("POST /api/daemon/tasks/task-1/start")) != 1 || len(multica.called("POST /api/daemon/tasks/task-1/session")) != 1 {
		t.Fatal("task was not started and pinned to its session exactly once")
	}
	oma.mu.Lock()
	defer oma.mu.Unlock()
	if prompt := oma.creates[0]["initial_events"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string); !strings.Contains(prompt, "Fix the build") {
		t.Fatalf("prompt lacks the issue read with the task's credential: %q", prompt)
	}
}

func TestBridgeFailsATaskWithoutAnOMAAgent(t *testing.T) {
	oma, omaURL := environmentOMA(t)
	multica, multicaURL := newFakeMultica(t)
	multica.enqueue(bridgeTask("task-1", `{}`))
	startBridge(t, multicaURL.URL, omaURL, &memJournal{})

	eventually(t, "the failure", func() bool { return multica.taskStatus("task-1") == "failed" })
	fail := multica.called("POST /api/daemon/tasks/task-1/fail")
	if len(fail) != 1 || !strings.Contains(fail[0]["error"].(string), "OMA agent") {
		t.Fatalf("fail = %v", fail)
	}
	if len(oma.creates) != 0 {
		t.Fatal("a session was created for a task without an agent")
	}
}

func TestBridgeStopsTheSessionOfACancelledTask(t *testing.T) {
	fastCancelPolling(t, time.Second)
	oma, omaURL := environmentOMA(t)
	multica, multicaURL := newFakeMultica(t)
	multica.issueKey = "mat_task_task-1"
	multica.enqueue(bridgeTask("task-1", `{"oma_agent_id":"agent_1"}`))
	journal := &memJournal{}
	startBridge(t, multicaURL.URL, omaURL, journal)

	eventually(t, "the session", func() bool { return oma.session("sess_1") != nil })
	oma.mu.Lock()
	oma.sessions["sess_1"].statuses = []string{"running", "idle"}
	oma.mu.Unlock()
	multica.mu.Lock()
	multica.status["task-1"] = "cancelled"
	multica.mu.Unlock()
	eventually(t, "the cancel acknowledgement", func() bool { return len(multica.called("POST /api/daemon/tasks/task-1/cancel-ack")) == 1 })
	oma.mu.Lock()
	interrupts := oma.interrupts
	oma.mu.Unlock()
	if interrupts != 1 {
		t.Fatalf("interrupts = %d", interrupts)
	}
	raw, _ := journal.load(context.Background())
	j, _ := DecodeJournal(raw)
	if len(j.Runs) != 0 {
		t.Fatalf("cancelled run kept: %+v", j.Runs)
	}
}
