package omaruntime

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const (
	multicaMCP = "http://multica.test/api/mcp"
	gitMCP     = "http://git-gw.test/mcp"
)

func vaultSpec(vaultID, ticket string) VaultSpec {
	return VaultSpec{
		VaultID: vaultID, DisplayName: "Multica MUL-1", Ticket: ticket, URLs: []string{multicaMCP, gitMCP},
		Metadata: map[string]string{MetaWorkspaceID: testWorkspace, MetaIssueID: "issue-1"},
	}
}

func TestPrepareVaultCreatesOnceAndReplacesTheBearer(t *testing.T) {
	oma, srv := newFakeOMA(t)
	c := newClient("OMA", srv.URL, "k", "")
	ctx := context.Background()

	id, err := c.PrepareVault(ctx, vaultSpec("", "mat_first"))
	if err != nil || id != "vlt_1" {
		t.Fatalf("id = %q, err = %v", id, err)
	}
	want := map[string]string{multicaMCP: "mat_first", gitMCP: "mat_first"}
	if got := oma.bearers(id); !reflect.DeepEqual(got, want) {
		t.Fatalf("bearers = %v", got)
	}

	// The next run's token replaces both bearers in the same vault.
	for range 2 {
		again, err := c.PrepareVault(ctx, vaultSpec(id, "mat_second"))
		if err != nil || again != id {
			t.Fatalf("id = %q, err = %v", again, err)
		}
		if got := oma.bearers(id); !reflect.DeepEqual(got, map[string]string{multicaMCP: "mat_second", gitMCP: "mat_second"}) {
			t.Fatalf("bearers after rotation = %v", got)
		}
	}
	if oma.vaultCreates != 1 || len(oma.vaults["vlt_1"].credentials) != 2 {
		t.Fatalf("vaults created = %d, credentials = %d; want one vault with one credential per URL", oma.vaultCreates, len(oma.vaults["vlt_1"].credentials))
	}
}

func TestPrepareVaultReplacesAVaultThatIsGone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*fakeOMA)
	}{
		{"missing", func(*fakeOMA) {}},
		{"archived", func(f *fakeOMA) { f.vaults["vlt_old"] = &fakeVault{id: "vlt_old", archived: true} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oma, srv := newFakeOMA(t)
			tc.setup(oma)
			id, err := newClient("OMA", srv.URL, "k", "").PrepareVault(context.Background(), vaultSpec("vlt_old", "mat_x"))
			if err != nil || id == "vlt_old" || oma.bearers(id)[multicaMCP] != "mat_x" {
				t.Fatalf("id = %q, err = %v, bearers = %v", id, err, oma.bearers(id))
			}
		})
	}
}

// A credential another run already made for a URL (the listing does not show
// it yet) is found again and replaced, not duplicated.
func TestPrepareVaultSettlesACredentialItDidNotSee(t *testing.T) {
	oma, srv := newFakeOMA(t)
	c := newClient("OMA", srv.URL, "k", "")
	id, err := c.PrepareVault(context.Background(), vaultSpec("", "mat_first"))
	if err != nil {
		t.Fatal(err)
	}
	oma.staleList = true
	if _, err := c.PrepareVault(context.Background(), vaultSpec(id, "mat_second")); err != nil {
		t.Fatal(err)
	}
	if got := oma.bearers(id); !reflect.DeepEqual(got, map[string]string{multicaMCP: "mat_second", gitMCP: "mat_second"}) || len(oma.vaults[id].credentials) != 2 {
		t.Fatalf("bearers = %v, credentials = %d", got, len(oma.vaults[id].credentials))
	}
}

func TestPrepareVaultNeedsAToken(t *testing.T) {
	_, srv := newFakeOMA(t)
	if _, err := newClient("OMA", srv.URL, "k", "").PrepareVault(context.Background(), vaultSpec("", "")); err == nil {
		t.Fatal("a vault without a token was prepared")
	}
}

func TestSessionVaultReadsTheVaultTheSessionWasMadeWith(t *testing.T) {
	oma, srv := newFakeOMA(t)
	c := newClient("OMA", srv.URL, "k", "")
	oma.addSession("sess_a", testAgent, testEnv, "idle", map[string]string{}).vaultIDs = []string{"vlt_7"}
	oma.addSession("sess_b", testAgent, testEnv, "idle", map[string]string{})
	for session, want := range map[string]string{"sess_a": "vlt_7", "sess_b": "", "sess_gone": ""} {
		if got, err := c.SessionVault(context.Background(), session); err != nil || got != want {
			t.Errorf("SessionVault(%s) = %q, %v; want %q", session, got, err, want)
		}
	}
}

func bridgeWithMCP(cfg *BridgeConfig) {
	cfg.MulticaMCPURL = multicaMCP
	cfg.Conn.GitGatewayURL = gitMCP
}

func claimTask(multica *fakeMultica, id, prior string) {
	task := bridgeTask(id, `{"oma_agent_id":"agent_1"}`)
	task.PriorSessionID = prior
	multica.enqueue(task)
}

func TestBridgePreparesTheIssueVaultAndReusesItForAFollowUp(t *testing.T) {
	oma, omaURL := environmentOMA(t)
	multica, multicaURL := newFakeMultica(t)
	claimTask(multica, "task-1", "")
	startBridge(t, multicaURL.URL, omaURL, &memJournal{}, bridgeWithMCP)

	eventually(t, "the first session", func() bool { return oma.session("sess_1") != nil })
	oma.mu.Lock()
	first := oma.creates[0]
	oma.mu.Unlock()
	body, _ := json.Marshal(first)
	for _, leak := range []string{"mat_", "oma-sealed-key"} {
		if strings.Contains(string(body), leak) {
			t.Fatalf("the create request carries a credential (%s): %s", leak, body)
		}
	}
	if got := first["vault_ids"]; !reflect.DeepEqual(got, []any{"vlt_1"}) {
		t.Fatalf("vault_ids = %v", got)
	}
	meta := first["metadata"].(map[string]any)
	if meta[MetaTaskID] != "task-1" || meta[MetaWorkspaceID] != testWorkspace || meta[MetaIssueID] != "issue-1" || meta[MetaRequesterID] != "user-7" {
		t.Fatalf("metadata = %v", meta)
	}
	if got := oma.bearers("vlt_1"); !reflect.DeepEqual(got, map[string]string{multicaMCP: "mat_task_task-1", gitMCP: "mat_task_task-1"}) {
		t.Fatalf("bearers = %v", got)
	}

	oma.message("sess_1", "evt_1", "2026-01-01T00:00:01Z", "first done")
	oma.idle("sess_1", "evt_2", "2026-01-01T00:00:02Z", "end_turn")
	eventually(t, "the first completion", func() bool { return multica.taskStatus("task-1") == "completed" })

	// A comment later: a new task, a new token, the same session and vault.
	claimTask(multica, "task-2", "sess_1")
	eventually(t, "the follow-up message", func() bool {
		oma.mu.Lock()
		defer oma.mu.Unlock()
		return len(oma.sends) == 1
	})
	oma.mu.Lock()
	defer oma.mu.Unlock()
	if len(oma.creates) != 1 || oma.vaultCreates != 1 || len(oma.vaults) != 1 {
		t.Fatalf("creates = %d, vaults created = %d; the follow-up must reuse the session and the vault", len(oma.creates), oma.vaultCreates)
	}
	for _, url := range []string{multicaMCP, gitMCP} {
		for _, c := range oma.vaults["vlt_1"].credentials {
			if c.url == url && c.ticket != "mat_task_task-2" {
				t.Errorf("bearer of %s = %q after the follow-up, want the new task's token", url, c.ticket)
			}
		}
	}
	// Its MCP servers did not change; only the task the session now works for.
	if got, want := mustJSON(t, oma.updates), `[{"metadata":{"multica_task_id":"task-2"}}]`; got != want {
		t.Fatalf("session updates = %s, want %s", got, want)
	}
	for _, raw := range oma.vaultBodies {
		if !strings.Contains(raw, `"auth"`) && strings.Contains(raw, "mat_") {
			t.Fatalf("a vault request other than a credential carries the token: %s", raw)
		}
	}
}

// The bridge rotated the vault, journaled the run and stopped before it sent
// anything. The next bridge submits exactly once and does not rotate again.
func TestBridgeCrashAfterRotationSubmitsOnce(t *testing.T) {
	oma, omaURL := environmentOMA(t)
	multica, multicaURL := newFakeMultica(t)
	claimTask(multica, "task-1", "")
	journal := &memJournal{}

	before := newTestBridge(t, multicaURL.URL, omaURL, journal, bridgeWithMCP)
	s, err := Open(context.Background(), before.cfg.Conn, journal.load, journal.store, before.cfg.Sessions)
	if err != nil {
		t.Fatal(err)
	}
	before.sessions, before.runtimeID = s, testRuntime
	r, err := before.claim(context.Background())
	if err != nil || r == nil {
		t.Fatalf("claim = %v, %v", r, err)
	}
	if got := oma.bearers("vlt_1"); got[multicaMCP] != "mat_task_task-1" || len(oma.creates) != 0 {
		t.Fatalf("bearers = %v, creates = %d; the vault must be rotated before anything is submitted", got, len(oma.creates))
	}

	startBridge(t, multicaURL.URL, omaURL, journal, bridgeWithMCP)
	eventually(t, "the session", func() bool { return oma.session("sess_1") != nil })
	oma.message("sess_1", "evt_1", "2026-01-01T00:00:01Z", "done")
	oma.idle("sess_1", "evt_2", "2026-01-01T00:00:02Z", "end_turn")
	eventually(t, "completion", func() bool { return multica.taskStatus("task-1") == "completed" })
	oma.mu.Lock()
	defer oma.mu.Unlock()
	if len(oma.creates) != 1 || len(oma.sends) != 0 || oma.vaultCreates != 1 {
		t.Fatalf("creates = %d, sends = %d, vaults created = %d; want one submission", len(oma.creates), len(oma.sends), oma.vaultCreates)
	}
	for _, c := range oma.vaults["vlt_1"].credentials {
		if c.updates != 0 {
			t.Fatalf("credential %s was rotated again after the restart", c.url)
		}
	}
}

func TestBridgeWithoutPublicURLAttachesNoVaultOrServers(t *testing.T) {
	oma, omaURL := environmentOMA(t)
	multica, multicaURL := newFakeMultica(t)
	claimTask(multica, "task-1", "")
	startBridge(t, multicaURL.URL, omaURL, &memJournal{})
	eventually(t, "the session", func() bool { return oma.session("sess_1") != nil })
	oma.mu.Lock()
	defer oma.mu.Unlock()
	if oma.vaultCreates != 0 || oma.creates[0]["agent"] != testAgent || oma.creates[0]["vault_ids"] != nil && len(oma.creates[0]["vault_ids"].([]any)) != 0 {
		t.Fatalf("create = %v, vaults created = %d", oma.creates[0], oma.vaultCreates)
	}
}

func TestBridgeRefusesATaskWhenOMARefusesTheVault(t *testing.T) {
	oma, omaURL := environmentOMA(t)
	multica, multicaURL := newFakeMultica(t)
	claimTask(multica, "task-1", "")
	oma.mu.Lock()
	oma.vaultStatus = http.StatusForbidden
	oma.mu.Unlock()
	startBridge(t, multicaURL.URL, omaURL, &memJournal{}, bridgeWithMCP)
	eventually(t, "the failure", func() bool { return multica.taskStatus("task-1") == "failed" })
	fail := multica.called("POST /api/daemon/tasks/task-1/fail")
	if len(fail) != 1 || !strings.Contains(fail[0]["error"].(string), "vault") || strings.Contains(fail[0]["error"].(string), "mat_") {
		t.Fatalf("fail = %v", fail)
	}
	if len(oma.creates) != 0 {
		t.Fatal("a session was created without its vault")
	}
}
