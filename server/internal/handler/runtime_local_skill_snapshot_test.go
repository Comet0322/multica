package handler

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestRuntimeLocalSkillSnapshot(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID := dbfx.Runtime(t, "Snapshot runtime", testutil.Cols{"daemon_id": "snapshot-daemon", "provider": "claude", "status": "offline", "runtime_mode": "local"})
	dbfx.Cleanup(t, "DELETE FROM runtime_local_skill_snapshot WHERE runtime_id = $1", runtimeID)
	h := *testHandler
	h.LocalSkillListStore = nil // Snapshot reads must not enqueue or poll daemon work.
	recorder := &runtimeLocalSkillPendingWorkRecorder{}
	h.DaemonPendingWork = recorder
	const daemonID = "snapshot-daemon"
	digest := "sha256:" + strings.Repeat("a", 64)
	one := RuntimeLocalSkillSummary{Key: "one", Name: "One", Provider: "claude", Root: "provider", SourcePath: "~/.claude/skills/one", FileCount: 1, CanDisable: true}
	two := RuntimeLocalSkillSummary{Key: "p:two", Name: "p:two", Provider: "claude", Root: "plugin", Plugin: "p@market", SourcePath: "~/plugin/skills/two", FileCount: 2, CanDisable: true}
	payload := func(generation int, skills ...RuntimeLocalSkillSummary) map[string]any {
		return map[string]any{"image_digest": digest, "generation": generation, "supported": true, "skills": skills}
	}
	put := func(daemon string, body any) *http.Request {
		return withURLParam(newDaemonTokenRequest(http.MethodPut, "/snapshot", body, testWorkspaceID, daemon), "runtimeId", runtimeID)
	}
	publish := func(body any, want int) {
		t.Helper()
		testutil.Call(t, h.PublishLocalSkillSnapshot, put(daemonID, body)).Want(want)
	}
	type response struct {
		RuntimeLocalSkillListRequest
		Generation  int64     `json:"generation"`
		VerifiedAt  time.Time `json:"verified_at"`
		ImageDigest string    `json:"image_digest"`
	}
	read := func() response {
		var res response
		testutil.Call(t, h.InitiateListLocalSkills, withURLParam(newRequest(http.MethodPost, "/local-skills", nil), "runtimeId", runtimeID)).Want(200).JSON(&res)
		return res
	}
	testutil.Call(t, h.PublishLocalSkillSnapshot, put("other", payload(1, one))).Want(404)
	publish(payload(1, two, one), 200)
	first := read()
	if first.Status != "completed" || first.Generation != 1 || first.ImageDigest != digest || !first.Supported || len(first.Skills) != 2 || first.Skills[0] != one || first.Skills[1] != two || first.VerifiedAt.IsZero() {
		t.Fatalf("unexpected snapshot: %+v", first)
	}
	publish(payload(1, one, two), 200)
	repeat := read()
	if !repeat.VerifiedAt.After(first.VerifiedAt) || repeat.ID != first.ID {
		t.Fatalf("repeat did not verify snapshot: %+v", repeat)
	}
	fault := h
	fault.Queries = db.New(requestCancellationDB{DBTX: testPool, query: "GetRuntimeLocalSkillSnapshot", err: errors.New("database unavailable")})
	testutil.Call(t, fault.InitiateListLocalSkills, withURLParam(newRequest(http.MethodPost, "/local-skills", nil), "runtimeId", runtimeID)).Want(500)
	fault.Queries = db.New(requestCancellationDB{DBTX: testPool, query: "PublishRuntimeLocalSkillSnapshot", err: errors.New("database unavailable")})
	testutil.Call(t, fault.PublishLocalSkillSnapshot, put(daemonID, payload(2, one))).Want(500)
	publish(payload(1, one), 409)
	changed := payload(1, one, two)
	changed["image_digest"] = "sha256:" + strings.Repeat("b", 64)
	publish(changed, 409)
	for field, value := range map[string]any{"generation": 0, "supported": nil, "skills": nil, "image_digest": "latest", "unknown": "ignored"} {
		invalid := payload(2, one)
		invalid[field] = value
		publish(invalid, 400)
	}
	publish(payload(2, one, one), 400)
	wrong := one
	wrong.Provider = "codex"
	publish(payload(2, wrong), 400)
	if got := read(); !got.VerifiedAt.Equal(repeat.VerifiedAt) {
		t.Fatal("rejected write refreshed snapshot")
	}
	testutil.Call(t, h.GetLocalSkillListRequest, withURLParams(newRequest(http.MethodGet, "/local-skills/"+first.ID, nil), "runtimeId", runtimeID, "requestId", first.ID)).Want(200)
	codes := make(chan int, 10)
	for generation := 2; generation <= 11; generation++ {
		go func() {
			skill := one
			skill.Name = fmt.Sprint(generation)
			w := httptest.NewRecorder()
			h.PublishLocalSkillSnapshot(w, put(daemonID, payload(generation, skill)))
			codes <- w.Code
		}()
	}
	for range 10 {
		if code := <-codes; code != 200 && code != 409 {
			t.Errorf("concurrent publish %d", code)
		}
	}
	publish(payload(10, one), 409)
	if got := read(); got.Generation != 11 || len(got.Skills) != 1 || got.Skills[0].Name != "11" {
		t.Fatalf("lost latest generation: %+v", got)
	}
	publish(payload(12, []RuntimeLocalSkillSummary{}...), 200)
	if got := read(); got.Skills == nil || len(got.Skills) != 0 || !got.Supported || len(recorder.hints) != 0 {
		t.Fatalf("unexpected empty snapshot: %+v, wakeups %v", got, recorder.hints)
	}
	unsupported := payload(13, one)
	unsupported["supported"] = false
	publish(unsupported, 400)
	unsupported["skills"] = []RuntimeLocalSkillSummary{}
	publish(unsupported, 200)
	if got := read(); got.Supported || got.Skills == nil || len(got.Skills) != 0 {
		t.Fatalf("unexpected unsupported result: %+v", got)
	}
	if got := read(); got.McpServers != nil {
		t.Fatal("legacy snapshot gained MCP inventory")
	}
	a := RuntimeLocalMcpServerSummary{Name: "alpha", Transport: "stdio", Source: "User config", Enabled: true}
	b := RuntimeLocalMcpServerSummary{Name: "beta", Transport: "http", Source: "Claude Plugin · tools"}
	combined := func(g int, supported bool, servers ...RuntimeLocalMcpServerSummary) map[string]any {
		body := payload(g, one)
		body["mcp_supported"] = supported
		body["mcp_servers"] = append([]RuntimeLocalMcpServerSummary{}, servers...)
		return body
	}
	publish(combined(13, true, a, b), 409)
	testutil.Call(t, h.PublishLocalSkillSnapshot, put("other", combined(14, true, a))).Want(404)
	publish(combined(14, true, b, a), 200)
	verifiedMcp := read()
	member := createRuntimeLocalSkillTestMember(t, "member")
	testutil.Call(t, h.InitiateListLocalSkills, withURLParam(newRequestAsUser(member, http.MethodPost, "/local-skills", nil), "runtimeId", runtimeID)).Want(404)
	testutil.Call(t, h.GetLocalSkillListRequest, withURLParams(newRequestAsUser(member, http.MethodGet, "/local-skills/"+verifiedMcp.ID, nil), "runtimeId", runtimeID, "requestId", verifiedMcp.ID)).Want(404)
	var polled response
	testutil.Call(t, h.GetLocalSkillListRequest, withURLParams(newRequest(http.MethodGet, "/local-skills/"+verifiedMcp.ID, nil), "runtimeId", runtimeID, "requestId", verifiedMcp.ID)).Want(200).JSON(&polled)
	if len(polled.McpServers) != 2 || !polled.McpSupported {
		t.Fatal("poll lost MCP inventory")
	}
	if !verifiedMcp.McpSupported || len(verifiedMcp.McpServers) != 2 || verifiedMcp.McpServers[0] != a || verifiedMcp.McpServers[1] != b {
		t.Fatal("unexpected combined inventory")
	}
	publish(combined(14, true, a, b), 200)
	last := read()
	if !last.VerifiedAt.After(verifiedMcp.VerifiedAt) {
		t.Fatal("normalized replay did not verify")
	}
	publish(combined(14, true, a), 409)
	publish(combined(13, true), 409)
	publish(payload(14, one), 409)
	publish(payload(15, one), 409)
	publish(combined(15, false, a), 400)
	publish(combined(15, true, a, a), 400)
	oversized := make([]RuntimeLocalMcpServerSummary, 257)
	for i := range oversized {
		oversized[i] = a
		oversized[i].Name = fmt.Sprintf("server-%d", i)
	}
	publish(combined(15, true, oversized...), 400)
	a.Name = strings.Repeat("x", 129)
	publish(combined(15, true, a), 400)
	for _, field := range []string{"mcp_servers", "mcp_supported"} {
		invalid := combined(15, true)
		delete(invalid, field)
		publish(invalid, 400)
		invalid[field] = nil
		publish(invalid, 400)
	}
	for _, field := range []string{"name", "source", "transport", "url", "args", "env", "headers", "command", "enabled"} {
		entry := map[string]any{"name": "alpha", "transport": "stdio", "source": "User config", "enabled": true}
		entry[field] = "https://private"
		invalid := combined(15, true)
		invalid["mcp_servers"] = []any{entry}
		publish(invalid, 400)
	}
	if got := read(); !got.VerifiedAt.Equal(last.VerifiedAt) || len(got.McpServers) != 2 {
		t.Fatal("bad write replaced or refreshed inventory")
	}
	publish(combined(15, true), 200)
	if got := read(); !got.McpSupported || got.McpServers == nil || len(got.McpServers) != 0 {
		t.Fatal("missing verified empty inventory")
	}
	publish(combined(16, false), 200)
	if got := read(); got.McpSupported || got.McpServers == nil || len(got.McpServers) != 0 {
		t.Fatal("missing unsupported inventory")
	}
	if err := h.Queries.DeleteAgentRuntime(t.Context(), parseUUID(runtimeID)); err != nil {
		t.Fatal(err)
	}
	var remaining bool
	if err := testPool.QueryRow(t.Context(), "SELECT EXISTS(SELECT 1 FROM runtime_local_skill_snapshot WHERE runtime_id=$1)", runtimeID).Scan(&remaining); err != nil || remaining {
		t.Fatalf("snapshot cleanup: remaining=%t, err=%v", remaining, err)
	}
}
