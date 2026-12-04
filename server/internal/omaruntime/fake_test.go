package omaruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testWorkspace = "00000000-0000-4000-8000-000000000001"
	testEnv       = "env_1"
	testAgent     = "agent_1"
)

// fakeOMA serves the Managed Agents endpoints the runtime uses. Events are
// listed in ascending order with an opaque page cursor valid only with the
// filters of the request that issued it; created_at[gte] compares
// processed_at, as OMA does.
type fakeOMA struct {
	t        *testing.T
	mu       sync.Mutex
	sessions map[string]*fakeSession
	pageSize int
	issued   map[string]string

	creates      []map[string]any
	sends        []string
	interrupts   int
	eventQueries []url.Values
	paths        []string

	vaults       map[string]*fakeVault
	vaultCreates int
	updates      []map[string]any // session updates, as sent
	vaultBodies  []string         // every body sent to the vault endpoints
	staleList    bool             // the next credential listing is empty
	vaultStatus  int              // answers every vault request with this status

	skills         map[string]*fakeSkill
	agents         map[string]*fakeAgent
	skillCreates   int
	versionCreates int
	downloads      int

	createStatus    int // answers every create with this status
	loseCreates     int // creates that make a session but answer 502
	listStatus      int
	sendStatus      int
	interruptStatus int
}

// fakeVault holds credentials by the MCP server URL they serve; tokens are
// what the fake was last given, so tests can see what OMA would attach.
type fakeVault struct {
	id          string
	archived    bool
	credentials []*fakeCredential
}

type fakeCredential struct {
	id, url, ticket string
	updates         int
}

type fakeSession struct {
	id, agent, env string
	vaultIDs       []string
	mcpServers     []any
	metadata       map[string]string
	statuses       []string // successive GET statuses; the last one repeats
	// settleAfter models OMA finalizing an interrupted turn: the session
	// reads running until settleAfter has passed since its last accepted
	// interrupt, and every further interrupt restarts the clock (OMA rejects
	// the finalization in flight).
	settleAfter time.Duration
	idleAt      time.Time
	events      []map[string]any
}

func newFakeOMA(t *testing.T) (*fakeOMA, *httptest.Server) {
	t.Helper()
	f := &fakeOMA{t: t, sessions: map[string]*fakeSession{}, pageSize: 100, issued: map[string]string{}, vaults: map[string]*fakeVault{}}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	return f, s
}

func (f *fakeOMA) session(id string) *fakeSession {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessions[id]
}

// addSession makes a session as an earlier run left it.
func (f *fakeOMA) addSession(id, agent, env, status string, metadata map[string]string) *fakeSession {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := &fakeSession{id: id, agent: agent, env: env, metadata: metadata, statuses: []string{status}}
	f.sessions[id] = s
	return s
}

func (f *fakeOMA) add(session, id, typ, at string, fields map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e := map[string]any{"id": id, "type": typ, "processed_at": at}
	for k, v := range fields {
		e[k] = v
	}
	s := f.sessions[session]
	s.events = append(s.events, e)
}

func (f *fakeOMA) message(session, id, at, text string) {
	f.add(session, id, "agent.message", at, map[string]any{"content": []map[string]string{{"type": "text", "text": text}}})
}

func (f *fakeOMA) idle(session, id, at, reason string) {
	f.add(session, id, "session.status_idle", at, map[string]any{"stop_reason": map[string]string{"type": reason}})
	f.mu.Lock()
	f.sessions[session].statuses = []string{"idle"}
	f.mu.Unlock()
}

// filters encodes every query parameter except the page cursor.
func filters(q url.Values) string {
	rest := url.Values{}
	for k, v := range q {
		if k != "page" {
			rest[k] = v
		}
	}
	return rest.Encode()
}

func (f *fakeOMA) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = append(f.paths, r.Method+" "+r.URL.Path)
	w.Header().Set("Content-Type", "application/json")
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/sessions":
		f.create(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/sessions":
		f.list(w, r)
	case len(parts) == 2 && parts[0] == "agents" && r.Method == http.MethodGet:
		f.agentAPI(w, parts[1])
	case len(parts) >= 1 && parts[0] == "skills":
		f.skillAPI(w, r, parts)
	case len(parts) >= 1 && parts[0] == "vaults":
		f.vaultAPI(w, r, parts)
	case len(parts) >= 2 && parts[0] == "sessions":
		s := f.sessions[parts[1]]
		if s == nil {
			http.Error(w, `{"type":"error"}`, http.StatusNotFound)
			return
		}
		switch {
		case len(parts) == 2 && r.Method == http.MethodGet:
			status := s.statuses[0]
			if len(s.statuses) > 1 {
				s.statuses = s.statuses[1:]
			}
			if !s.idleAt.IsZero() && !time.Now().Before(s.idleAt) {
				status = "idle"
			}
			json.NewEncoder(w).Encode(map[string]any{"id": s.id, "status": status, "environment_id": s.env, "metadata": s.metadata, "vault_ids": append([]string{}, s.vaultIDs...), "agent": map[string]any{"id": s.agent, "type": "agent", "mcp_servers": append([]any{}, s.mcpServers...)}})
		case len(parts) == 2 && r.Method == http.MethodPost:
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			f.updates = append(f.updates, body)
			if agent, ok := body["agent"].(map[string]any); ok {
				s.mcpServers, _ = agent["mcp_servers"].([]any)
			}
			if patch, ok := body["metadata"].(map[string]any); ok {
				for k, v := range patch {
					if v == nil {
						delete(s.metadata, k)
					} else {
						s.metadata[k] = v.(string)
					}
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"id": s.id})
		case len(parts) == 3 && parts[2] == "events" && r.Method == http.MethodPost:
			f.send(w, r, s)
		case len(parts) == 3 && parts[2] == "events" && r.Method == http.MethodGet:
			f.events(w, r, s)
		default:
			http.NotFound(w, r)
		}
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeOMA) create(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		f.t.Errorf("create body: %v", err)
	}
	f.creates = append(f.creates, body)
	if f.createStatus != 0 {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(f.createStatus)
		return
	}
	id := fmt.Sprintf("sess_%d", len(f.sessions)+1)
	metadata := map[string]string{}
	if _, ok := body["vault_ids"]; !ok {
		body["vault_ids"] = []any{}
	}
	for k, v := range body["metadata"].(map[string]any) {
		metadata[k] = v.(string)
	}
	agent, _ := body["agent"].(string)
	if obj, ok := body["agent"].(map[string]any); ok {
		agent = obj["id"].(string)
	}
	session := &fakeSession{id: id, agent: agent, env: body["environment_id"].(string), metadata: metadata, statuses: []string{"running"}}
	if obj, ok := body["agent"].(map[string]any); ok {
		session.mcpServers, _ = obj["mcp_servers"].([]any)
	}
	for _, v := range body["vault_ids"].([]any) {
		session.vaultIDs = append(session.vaultIDs, v.(string))
	}
	f.sessions[id] = session
	if f.loseCreates > 0 {
		f.loseCreates--
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"id": id, "status": "running"})
}

func (f *fakeOMA) list(w http.ResponseWriter, r *http.Request) {
	if f.listStatus != 0 {
		w.WriteHeader(f.listStatus)
		return
	}
	q := r.URL.Query()
	var ids []string
	for id, s := range f.sessions {
		if s.agent == q.Get("agent_id") {
			ids = append(ids, id)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	data := []map[string]any{}
	for _, id := range ids {
		data = append(data, map[string]any{"id": id, "metadata": f.sessions[id].metadata})
	}
	json.NewEncoder(w).Encode(map[string]any{"data": data, "next_page": nil})
}

func (f *fakeOMA) send(w http.ResponseWriter, r *http.Request, s *fakeSession) {
	var body struct {
		Events []map[string]any `json:"events"`
	}
	json.NewDecoder(r.Body).Decode(&body)
	if len(body.Events) != 1 {
		f.t.Errorf("events sent together: %v", body.Events)
	}
	e := body.Events[0]
	switch e["type"] {
	case "user.interrupt":
		f.interrupts++
		if len(e) != 1 {
			f.t.Errorf("interrupt must be sent alone: %v", e)
		}
		if f.interruptStatus != 0 {
			w.WriteHeader(f.interruptStatus)
			return
		}
		if s.settleAfter > 0 {
			s.idleAt = time.Now().Add(s.settleAfter)
		}
	case "user.message":
		text := e["content"].([]any)[0].(map[string]any)["text"].(string)
		f.sends = append(f.sends, text)
		if f.sendStatus != 0 {
			w.WriteHeader(f.sendStatus)
			return
		}
		s.events = append(s.events, map[string]any{"id": fmt.Sprintf("evt_sent_%d", len(f.sends)), "type": "user.message", "processed_at": "2026-01-01T00:00:00Z", "content": e["content"]})
	}
	json.NewEncoder(w).Encode(map[string]any{"data": []any{e}})
}

func (f *fakeOMA) events(w http.ResponseWriter, r *http.Request, s *fakeSession) {
	q := r.URL.Query()
	f.eventQueries = append(f.eventQueries, q)
	if q.Get("order") != "asc" {
		f.t.Errorf("unsupported event query %s", r.URL.RawQuery)
	}
	start := 0
	if p := q.Get("page"); p != "" {
		n, err := strconv.Atoi(strings.TrimPrefix(p, "page_"))
		if err != nil {
			f.t.Errorf("unknown page cursor %q", p)
		}
		if want, ok := f.issued[p]; !ok || filters(q) != want {
			f.t.Errorf("page %s requested with filters %q, issued with %q", p, filters(q), want)
		}
		start = n
	} else if gte := q.Get("created_at[gte]"); gte != "" {
		start = len(s.events)
		for i, e := range s.events {
			if at, _ := e["processed_at"].(string); at >= gte {
				start = i
				break
			}
		}
	}
	end := min(start+f.pageSize, len(s.events))
	body := map[string]any{"data": s.events[start:end], "next_page": nil}
	if end < len(s.events) {
		next := fmt.Sprintf("page_%d", end)
		f.issued[next] = filters(q)
		body["next_page"] = next
	}
	json.NewEncoder(w).Encode(body)
}

// memJournal is the bridge's journal store; reopening it is a restart.
type memJournal struct {
	mu  sync.Mutex
	raw []byte
}

func (m *memJournal) load(context.Context) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]byte(nil), m.raw...), nil
}

func (m *memJournal) store(_ context.Context, b []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.raw = append([]byte(nil), b...)
	return nil
}

type harness struct {
	t        *testing.T
	oma      *fakeOMA
	url      string
	journal  *memJournal
	s        *Sessions
	messages []Message
	// failReport fails the first report of a text message with this content.
	failReport string
}

func setup(t *testing.T) *harness {
	t.Helper()
	f, srv := newFakeOMA(t)
	h := &harness{t: t, oma: f, url: srv.URL, journal: &memJournal{}}
	h.restart()
	return h
}

// restart reopens Sessions from the stored journal, as a new process would.
func (h *harness) restart() {
	h.t.Helper()
	s, err := Open(context.Background(), testConnection(h.url), h.journal.load, h.journal.store, Options{})
	if err != nil {
		h.t.Fatal(err)
	}
	h.s = s
}

func (h *harness) report(_ context.Context, m Message) error {
	if h.failReport != "" && m.Content == h.failReport {
		h.failReport = ""
		return fmt.Errorf("Multica unavailable")
	}
	h.messages = append(h.messages, m)
	return nil
}

func (h *harness) advance(r *Run) error { return h.s.Advance(context.Background(), r, h.report) }

// run returns the journal's run for a task after a restart-safe lookup.
func (h *harness) run(taskID string) *Run { return h.s.j.find(taskID) }

func (h *harness) start(taskID string, prior string) *Run {
	h.t.Helper()
	plan := testPlan(h.t, taskID, prior)
	r, err := h.s.Start(taskID, plan)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *harness) texts() string {
	var out []string
	for _, m := range h.messages {
		out = append(out, m.Content)
	}
	return strings.Join(out, ",")
}

func testConnection(baseURL string) Connection {
	return Connection{BaseURL: baseURL, APITicket: "oma-sealed-key", EnvironmentID: testEnv, MaxConcurrency: 2}
}

func testTask(id, prior string) ClaimedTask {
	return ClaimedTask{
		ID: id, WorkspaceID: testWorkspace, IssueID: "issue-1", IssueIdentifier: "MUL-1",
		AuthTicket: "mat_task_" + id, PriorSessionID: prior, Agent: &ClaimedAgent{Instructions: "Be brief."},
	}
}

func testPlan(t *testing.T, taskID, prior string) SessionPlan {
	t.Helper()
	plan, err := BuildPlan(testTask(taskID, prior), testConnection("http://oma.test/v1"), AgentConfig{OMAAgentID: testAgent}, TaskContext{IssueTitle: "Fix it", VaultID: "vlt_issue"})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func fastCancelPolling(t *testing.T, wait time.Duration) {
	t.Helper()
	oldWait, oldPoll := cancelConfirmWait, cancelConfirmPoll
	cancelConfirmWait, cancelConfirmPoll = wait, time.Millisecond
	t.Cleanup(func() { cancelConfirmWait, cancelConfirmPoll = oldWait, oldPoll })
}

// fixture decodes a response body recorded from a real OMA by the live test
// (live_test.go, OMA_LIVE_RECORD).
func fixture(t testing.TB, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return v
}

// vaultAPI serves the vault endpoints the runtime uses. One credential per
// MCP server URL, as OMA enforces.
func (f *fakeOMA) vaultAPI(w http.ResponseWriter, r *http.Request, parts []string) {
	var body map[string]any
	if r.Method == http.MethodPost {
		raw, _ := io.ReadAll(r.Body)
		f.vaultBodies = append(f.vaultBodies, string(raw))
		json.Unmarshal(raw, &body)
	}
	if f.vaultStatus != 0 {
		w.WriteHeader(f.vaultStatus)
		return
	}
	switch {
	case len(parts) == 1 && r.Method == http.MethodPost:
		f.vaultCreates++
		v := &fakeVault{id: fmt.Sprintf("vlt_%d", len(f.vaults)+1)}
		f.vaults[v.id] = v
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"id": v.id, "archived_at": nil, "display_name": body["display_name"]})
		return
	case len(parts) < 2 || f.vaults[parts[1]] == nil:
		http.Error(w, `{"type":"error"}`, http.StatusNotFound)
		return
	}
	v := f.vaults[parts[1]]
	switch {
	case len(parts) == 2 && r.Method == http.MethodGet:
		var archived any
		if v.archived {
			archived = "2026-01-01T00:00:00Z"
		}
		json.NewEncoder(w).Encode(map[string]any{"id": v.id, "archived_at": archived})
	case len(parts) == 3 && parts[2] == "credentials" && r.Method == http.MethodGet:
		data := []map[string]any{}
		stale := f.staleList
		f.staleList = false
		for _, c := range v.credentials {
			if stale {
				break
			}
			data = append(data, map[string]any{"id": c.id, "auth": map[string]any{"type": "static_bearer", "mcp_server_url": c.url}})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data, "next_page": nil})
	case len(parts) == 3 && parts[2] == "credentials" && r.Method == http.MethodPost:
		auth := body["auth"].(map[string]any)
		url, _ := auth["mcp_server_url"].(string)
		for _, c := range v.credentials {
			if c.url == url {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		c := &fakeCredential{id: fmt.Sprintf("cred_%s_%d", v.id, len(v.credentials)+1), url: url, ticket: auth["token"].(string)}
		v.credentials = append(v.credentials, c)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"id": c.id})
	case len(parts) == 4 && parts[2] == "credentials" && r.Method == http.MethodPost:
		for _, c := range v.credentials {
			if c.id == parts[3] {
				c.ticket = body["auth"].(map[string]any)["token"].(string)
				c.updates++
				json.NewEncoder(w).Encode(map[string]any{"id": c.id})
				return
			}
		}
		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

// bearers maps each MCP server URL of a vault to the token OMA would attach.
func (f *fakeOMA) bearers(vaultID string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	if v := f.vaults[vaultID]; v != nil {
		for _, c := range v.credentials {
			out[c.url] = c.ticket
		}
	}
	return out
}
