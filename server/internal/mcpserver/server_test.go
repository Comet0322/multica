package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A client on protocol 2026-07-28 opens a subscriptions/listen stream when
// the server advertises tools.listChanged, and waits for the stream's first
// event before it treats the connection as ready. Behind a proxy that
// buffers response bodies that event never arrives (25 s stall in Claude
// Code 2.1.303). The tool set is fixed, so the server must not advertise it,
// in either handshake.
func TestServerDoesNotAdvertiseToolListChanges(t *testing.T) {
	srv := newMCPServer()
	srv.AddTool(&mcp.Tool{Name: "noop", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	ts := httptest.NewServer(newHandler(srv))
	defer ts.Close()

	post := func(t *testing.T, version, method, body string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Protocol-Version", version)
		req.Header.Set("Mcp-Method", method)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d", method, resp.StatusCode)
		}
		var out struct{ Result map[string]any }
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return out.Result
	}
	tools := func(t *testing.T, result map[string]any) map[string]any {
		t.Helper()
		caps, _ := result["capabilities"].(map[string]any)
		tl, ok := caps["tools"].(map[string]any)
		if !ok {
			t.Fatalf("no tools capability in %v", caps)
		}
		return tl
	}

	t.Run("server/discover (2026-07-28)", func(t *testing.T) {
		got := tools(t, post(t, "2026-07-28", "server/discover",
			`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"t","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`))
		if got["listChanged"] == true {
			t.Fatalf("tools.listChanged advertised: %v", got)
		}
	})
	t.Run("initialize (2025-06-18)", func(t *testing.T) {
		got := tools(t, post(t, "2025-06-18", "initialize",
			`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
		if got["listChanged"] == true {
			t.Fatalf("tools.listChanged advertised: %v", got)
		}
	})
}
