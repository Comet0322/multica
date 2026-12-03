package omaruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// turnServer is a Multica that also takes the writes a leader's or a
// quick-create's delivery makes with the task token. A write is recorded
// before respond decides its answer, so a test can lose the response of a
// write that happened.
type turnServer struct {
	*fakeMultica
	wmu         sync.Mutex
	comments    []map[string]any
	evaluations []map[string]any
	issues      []map[string]any
	// authorization is the credential of each write, in order.
	authorization []string
	counts        map[string]int
	// respond answers the n-th (from 1) request of a kind: "comments",
	// "squad-evaluated", "issues" or "complete". Nil answers 200/201 as Multica does.
	respond map[string]func(n int) (int, string)
}

func newTurnServer(t *testing.T) (*turnServer, *httptest.Server) {
	f := &fakeMultica{status: map[string]string{}, bodies: map[string][]map[string]any{}}
	ts := &turnServer{fakeMultica: f, counts: map[string]int{}, respond: map[string]func(int) (int, string){}}
	s := httptest.NewServer(ts)
	t.Cleanup(s.Close)
	return ts, s
}

func (ts *turnServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	kind := ""
	switch {
	case r.Method == http.MethodPost && len(parts) == 4 && parts[1] == "issues" && (parts[3] == "comments" || parts[3] == "squad-evaluated"):
		kind = parts[3]
	case r.Method == http.MethodPost && r.URL.Path == "/api/issues":
		kind = "issues"
	case r.Method == http.MethodPost && len(parts) == 5 && parts[2] == "tasks" && parts[4] == "complete":
		kind = "complete"
	}
	if kind == "" {
		ts.fakeMultica.ServeHTTP(w, r)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	ts.wmu.Lock()
	ts.counts[kind]++
	n := ts.counts[kind]
	respond := ts.respond[kind]
	ts.wmu.Unlock()
	status, answer := http.StatusOK, `{}`
	if kind == "comments" || kind == "issues" {
		status, answer = http.StatusCreated, `{"id":"c-1","identifier":"MUL-9","trigger_outcomes":[]}`
	}
	if respond != nil {
		status, answer = respond(n)
	}
	// A write happened when Multica answered it, or when the answer was lost
	// in a server error; a refusal or a rate limit changed nothing.
	if kind != "complete" && (status < 300 || status >= 500) {
		ts.wmu.Lock()
		switch kind {
		case "comments":
			ts.comments = append(ts.comments, body)
		case "squad-evaluated":
			ts.evaluations = append(ts.evaluations, body)
		case "issues":
			ts.issues = append(ts.issues, body)
		}
		ts.authorization = append(ts.authorization, r.Header.Get("Authorization"))
		ts.wmu.Unlock()
	}
	if kind == "complete" && status < 300 {
		// The fake's own bookkeeping, and its record of the body.
		r.Body = io.NopCloser(strings.NewReader(string(raw)))
		ts.fakeMultica.ServeHTTP(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprint(w, answer)
}

func (ts *turnServer) written() (comments, evaluations, issues int) {
	ts.wmu.Lock()
	defer ts.wmu.Unlock()
	return len(ts.comments), len(ts.evaluations), len(ts.issues)
}

// turnEnv is a bridge under test whose steps the test drives, so a restart is
// opening it again on the same journal.
type turnEnv struct {
	t       *testing.T
	oma     *fakeOMA
	omaURL  string
	ts      *turnServer
	url     string
	journal *memJournal
	b       *Bridge
}

func newTurnEnv(t *testing.T) *turnEnv {
	t.Helper()
	oma, omaURL := environmentOMA(t)
	ts, srv := newTurnServer(t)
	e := &turnEnv{t: t, oma: oma, omaURL: omaURL, ts: ts, url: srv.URL, journal: &memJournal{}}
	e.restart()
	return e
}

// restart drops the bridge, and with it the task tokens it held in memory.
func (e *turnEnv) restart() {
	e.t.Helper()
	b := newTestBridge(e.t, e.url, e.omaURL, e.journal, bridgeWithMCP)
	s, err := Open(context.Background(), b.cfg.Conn, e.journal.load, e.journal.store, b.cfg.Sessions)
	if err != nil {
		e.t.Fatal(err)
	}
	b.sessions = s
	if err := b.register(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	e.b = b
}

// step runs one bridge step and returns its error.
func (e *turnEnv) step() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return e.b.step(ctx)
}

// stepUntil steps until cond holds, tolerating the step errors a test provokes.
func (e *turnEnv) stepUntil(what string, cond func() bool) {
	e.t.Helper()
	for range 200 {
		_ = e.step()
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	e.t.Fatalf("timed out waiting for %s", what)
}

func (e *turnEnv) status(task string) func() bool {
	return func() bool { return e.ts.taskStatus(task) == "completed" || e.ts.taskStatus(task) == "failed" }
}

func (e *turnEnv) sessionCreated(id string) func() bool {
	return func() bool { return e.oma.session(id) != nil }
}

// reply ends a session's turn the way OMA does, with a last message and idle.
func (e *turnEnv) reply(session, n, text string) {
	e.oma.message(session, "evt_msg_"+n, "2026-01-01T00:00:01Z", text)
	e.oma.idle(session, "evt_idle_"+n, "2026-01-01T00:00:02Z", "end_turn")
}

func (e *turnEnv) completion(task, kind string) map[string]any {
	e.t.Helper()
	calls := e.ts.called("POST /api/daemon/tasks/" + task + "/" + kind)
	if len(calls) != 1 {
		e.t.Fatalf("%s calls for %s = %v", kind, task, calls)
	}
	return calls[0]
}

// createPrompt is the text of the first user message of the n-th created session.
func (e *turnEnv) createPrompt(n int) string {
	e.oma.mu.Lock()
	defer e.oma.mu.Unlock()
	return e.oma.creates[n]["initial_events"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
}
