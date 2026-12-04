package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// maxInlineAttachment caps what attachment_download returns inline.
const maxInlineAttachment = 1 << 20

// Server is the /api/mcp handler. It describes the CLI on the first request,
// so a server without the CLI binary starts and answers 503 here only.
type Server struct {
	queries *db.Queries

	mu      sync.Mutex
	handler http.Handler
}

func New(queries *db.Queries) *Server {
	return &Server{queries: queries}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h, err := s.load(r.Context())
	if err != nil {
		slog.Error("mcp: cannot describe the multica CLI", "error", err)
		http.Error(w, `{"error":"Multica MCP is unavailable"}`, http.StatusServiceUnavailable)
		return
	}
	h.ServeHTTP(w, r)
}

func (s *Server) load(ctx context.Context) (http.Handler, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.handler != nil {
		return s.handler, nil
	}
	runner, err := runnerFromEnv()
	if err != nil {
		return nil, err
	}
	cmds, err := runner.Describe(ctx)
	if err != nil {
		return nil, err
	}
	srv := newMCPServer()
	for _, t := range BuildTools(cmds) {
		srv.AddTool(&mcp.Tool{Name: t.Name, Description: t.Description + toolNotes[t.Name], InputSchema: t.InputSchema}, cliHandler(t, runner))
	}
	addIntentTools(srv, s.queries)
	s.handler = newHandler(srv)
	return s.handler, nil
}

func newMCPServer() *mcp.Server {
	return mcp.NewServer(&mcp.Implementation{Name: "multica", Version: "1"}, &mcp.ServerOptions{
		// The tool set is fixed once loaded, so the server never sends
		// tools/list_changed. Advertising it (the SDK's default) makes a
		// 2026-07-28 client open a subscriptions/listen stream and wait for
		// its first event before it reports the connection ready; a proxy
		// that buffers response bodies never delivers that event, and the
		// client gives up after 25 s.
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
}

func newHandler(srv *mcp.Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		// Every request carries its own task token; nothing is kept between requests.
		Stateless:    true,
		JSONResponse: true,
	})
}

// runnerFromEnv finds the CLI next to the server binary unless
// MULTICA_MCP_CLI names it, and calls this server on loopback unless
// MULTICA_MCP_SERVER_URL names another address.
func runnerFromEnv() (Runner, error) {
	cliPath := os.Getenv("MULTICA_MCP_CLI")
	if cliPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return Runner{}, err
		}
		cliPath = filepath.Join(filepath.Dir(exe), "multica")
	}
	serverURL := os.Getenv("MULTICA_MCP_SERVER_URL")
	if serverURL == "" {
		port := os.Getenv("PORT")
		if port == "" {
			port = "8080"
		}
		serverURL = "http://127.0.0.1:" + port
	}
	return Runner{CLIPath: cliPath, ServerURL: serverURL}, nil
}

// RequireTaskTicket admits only requests carrying a task token as a bearer;
// middleware.Auth then validates it and binds the task's identity.
func RequireTaskTicket(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer mat_") {
			http.Error(w, `{"error":"Multica MCP takes a task token: Authorization: Bearer mat_..."}`, http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func callerFrom(req *mcp.CallToolRequest) (Caller, error) {
	h := req.Extra.Header
	c := Caller{
		Ticket:      strings.TrimPrefix(h.Get("Authorization"), "Bearer "),
		WorkspaceID: h.Get("X-Workspace-ID"),
		AgentID:     h.Get("X-Agent-ID"),
		TaskID:      h.Get("X-Task-ID"),
	}
	if h.Get("X-Actor-Source") != "task_token" || c.TaskID == "" || c.WorkspaceID == "" {
		return Caller{}, fmt.Errorf("request is not authenticated with a task token")
	}
	return c, nil
}

var toolNotes = map[string]string{
	"attachment_download": "\n\nReturns the content inline instead of saving it, up to 1 MiB: an image as image content, UTF-8 text as text, anything else base64-encoded in a resource. Larger attachments are refused.",
}

func cliHandler(t Tool, runner Runner) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		caller, err := callerFrom(req)
		if err != nil {
			return nil, err
		}
		argv, err := t.Argv(req.Params.Arguments)
		if err != nil {
			return toolError(err.Error()), nil
		}
		dir, err := os.MkdirTemp("", "multica-mcp-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		download := filepath.Join(dir, "download")
		if t.Name == "attachment_download" {
			n := len(t.Command.Path)
			argv = append(append(argv[:n:n], "--output-dir="+download), argv[n:]...)
		}
		res, err := runner.Run(ctx, caller, argv, dir)
		if err != nil {
			return toolError(err.Error()), nil
		}
		if res.ExitCode != 0 {
			return toolError(strings.TrimSpace(string(res.Stderr) + "\n" + string(res.Stdout))), nil
		}
		if t.Name == "attachment_download" {
			return downloadResult(res.Stdout, download), nil
		}
		result := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(res.Stdout)}}}
		if stderr := strings.TrimSpace(string(res.Stderr)); stderr != "" {
			result.Content = append(result.Content, &mcp.TextContent{Text: stderr})
		}
		return result, nil
	}
}

// downloadResult returns the attachment's metadata, without the server-side
// path the CLI saved it to, and its content.
func downloadResult(stdout []byte, dir string) *mcp.CallToolResult {
	var meta map[string]any
	if err := json.Unmarshal(stdout, &meta); err != nil {
		return toolError("attachment download printed no metadata")
	}
	delete(meta, "path")
	text, err := json.Marshal(meta)
	if err != nil {
		return toolError(err.Error())
	}
	content, err := inlineDownload(dir)
	if err != nil {
		return toolError(err.Error())
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(text)}, content}}
}

// inlineDownload reads the one file `attachment download` saved in dir.
func inlineDownload(dir string) (mcp.Content, error) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		return nil, fmt.Errorf("attachment download saved no file")
	}
	path := filepath.Join(dir, entries[0].Name())
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > maxInlineAttachment {
		return nil, fmt.Errorf("attachment is %d bytes, more than the %d bytes returned inline", info.Size(), maxInlineAttachment)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	mime := http.DetectContentType(data)
	switch {
	case strings.HasPrefix(mime, "image/"):
		return &mcp.ImageContent{Data: data, MIMEType: mime}, nil
	case utf8.Valid(data):
		return &mcp.TextContent{Text: string(data)}, nil
	default:
		return &mcp.EmbeddedResource{Resource: &mcp.ResourceContents{
			URI:      "attachment:" + entries[0].Name(),
			MIMEType: mime,
			Blob:     data,
		}}, nil
	}
}

func toolError(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}
}
