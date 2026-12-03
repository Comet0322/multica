package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestQoderCatalogPaginationAndRedaction(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Authorization") != "Bearer private-token" {
			t.Error("missing credential")
		}
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			_, _ = w.Write([]byte(`{"data":[{"id":"env_first","name":"Web","config":{"secret":"do-not-expose"}},{"id":"env_archived","name":"Archived","archived_at":"2026-01-01"}],"has_more":true,"last_id":"env_archived"}`))
		} else {
			if r.URL.Query().Get("after_id") != "env_archived" {
				t.Error("missing pagination cursor")
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"env_second","name":"Build"}],"has_more":false}`))
		}
	}))
	defer server.Close()
	items, err := fetchQoderCatalog(context.Background(), server.URL, "private-token", "environments")
	if err != nil {
		t.Fatal(err)
	}
	if requests != 2 || len(items) != 2 || items[1].ID != "env_second" {
		t.Fatalf("unexpected catalog: %+v", items)
	}
	raw, _ := json.Marshal(items)
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "config") {
		t.Fatal("provider configuration leaked")
	}
}
func TestQoderCatalogRejectsMalformedAndRedactsErrors(t *testing.T) {
	for _, body := range []string{`{}`, `{"data":null}`, `{"data":[{"id":"wrong"}]}`, `{"data":[],"has_more":true}`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
		if _, err := fetchQoderCatalog(context.Background(), server.URL, "private-token", "environments"); err == nil {
			t.Errorf("accepted %s", body)
		}
		server.Close()
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "private-token", 401) }))
	defer server.Close()
	_, err := fetchQoderCatalog(context.Background(), server.URL, "private-token", "agents")
	if err == nil || strings.Contains(err.Error(), "private-token") {
		t.Fatal("provider error was not redacted")
	}
}

func TestQoderOverridesRejectedAtSave(t *testing.T) {
	if err := (qoderOverrides{mcpConfig: json.RawMessage(`{}`)}).validate("qoder_cloud"); err != nil {
		t.Fatalf("empty overrides rejected: %v", err)
	}
	for name, o := range map[string]qoderOverrides{
		"skills":         {skills: 1},
		"custom env":     {customEnv: 1},
		"custom args":    {customArgs: 1},
		"mcp config":     {mcpConfig: json.RawMessage(`{"mcpServers":{}}`)},
		"model":          {model: "gpt"},
		"thinking level": {thinkingLevel: "high"},
		"service tier":   {serviceTier: "priority"},
	} {
		if err := o.validate("qoder_cloud"); err == nil {
			t.Errorf("%s accepted for a Qoder agent", name)
		}
	}
}

// An agent on Open Managed Agents keeps skills, model and thinking level and
// is refused the settings only a local agent CLI takes.
func TestOMAOverridesRejectedAtSave(t *testing.T) {
	const provider = "open_managed_agents"
	if err := (qoderOverrides{skills: 3, model: "claude-opus", thinkingLevel: "high", mcpConfig: json.RawMessage(`{}`)}).validate(provider); err != nil {
		t.Fatalf("skills, model and thinking level refused: %v", err)
	}
	for want, o := range map[string]qoderOverrides{
		"custom environment variables": {customEnv: 1},
		"custom arguments":             {customArgs: 1},
		"per-agent MCP configuration":  {mcpConfig: json.RawMessage(`{"mcpServers":{}}`)},
		"service tier":                 {serviceTier: "priority"},
	} {
		if err := o.validate(provider); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	if err := (qoderOverrides{mcpServers: 1}).validate(provider); err == nil || !strings.HasPrefix(err.Error(), "per-agent MCP configuration") {
		t.Errorf("a workspace MCP server: %v", err)
	}
}
