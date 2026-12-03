// Package omaruntime runs Multica tasks as Open Managed Agents (OMA) sessions:
// what a run needs from OMA (SessionPlan), the Managed Agents client, the
// session events and the journal that lets a bridge resume after a restart.
// It talks to OMA only; reporting to Multica is the bridge's job.
package omaruntime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"strings"
)

// MaxConcurrencyLimit caps how many sessions one connection may run at once.
const MaxConcurrencyLimit = 10

// Connection is one workspace's OMA connection, saved encrypted with it.
type Connection struct {
	// BaseURL is OMA's Managed Agents API, e.g. http://oma.oma.svc:8787/v1.
	BaseURL string `json:"base_url"`
	// APITicket is the OMA API key the bridge authenticates with.
	APITicket     string `json:"api_key"`
	EnvironmentID string `json:"environment_id"`
	// GitGatewayURL is the git gateway's MCP endpoint; empty attaches none.
	GitGatewayURL  string `json:"git_gateway_url,omitempty"`
	MaxConcurrency int    `json:"max_concurrency"`
}

// Validate checks the connection's shape; whether OMA knows its environment
// is CheckEnvironment's job.
func (c Connection) Validate() error {
	if _, err := apiBase(c.BaseURL); err != nil {
		return err
	}
	if strings.TrimSpace(c.APITicket) == "" {
		return fmt.Errorf("OMA API key is required")
	}
	if strings.TrimSpace(c.EnvironmentID) == "" {
		return fmt.Errorf("OMA environment ID is required")
	}
	if c.GitGatewayURL != "" {
		if _, err := mcpURL(c.GitGatewayURL); err != nil {
			return fmt.Errorf("git gateway: %w", err)
		}
	}
	if c.MaxConcurrency < 1 || c.MaxConcurrency > MaxConcurrencyLimit {
		return fmt.Errorf("max concurrency must be between 1 and %d", MaxConcurrencyLimit)
	}
	return nil
}

// AgentConfig is the runtime_config of a Multica agent bound to OMA.
type AgentConfig struct {
	OMAAgentID string `json:"oma_agent_id"`
}

// ParseAgentConfig reads the binding stored on a Multica agent. Whether OMA
// has that agent is CheckAgent's job.
func ParseAgentConfig(raw json.RawMessage) (AgentConfig, error) {
	var cfg AgentConfig
	if err := json.Unmarshal(raw, &cfg); err != nil || strings.TrimSpace(cfg.OMAAgentID) == "" || len(cfg.OMAAgentID) > 256 {
		return AgentConfig{}, fmt.Errorf("associate an OMA agent in the Multica agent runtime configuration")
	}
	return cfg, nil
}

// TaskContext is what the bridge resolved for a task before planning: the
// issue as the task's own token reads it, who asked, the issue's vault and the
// attachments it already uploaded to OMA Files.
type TaskContext struct {
	IssueTitle       string
	IssueDescription string
	RequesterID      string
	// VaultID is the issue's OMA vault, whose bearer is the task token.
	VaultID     string
	Attachments []UploadedFile
	// UnavailableAttachments names the issue's attachments that could not be
	// carried into OMA, each with its reason; the prompt lists them.
	UnavailableAttachments []string
	// MulticaMCPURL is the Multica server's MCP endpoint; empty attaches none.
	MulticaMCPURL string
}

// UploadedFile is a Multica attachment already in OMA Files.
type UploadedFile struct {
	FileID   string
	Filename string
	// MountPath is where the file is mounted; empty takes the next free path
	// under AttachmentsDir for Filename.
	MountPath string
}

// SessionPlan is what one run needs from OMA. It holds no credential: the
// task token reaches OMA only through the vault.
type SessionPlan struct {
	Agent       string            `json:"agent"`
	MCPServers  []MCPServer       `json:"mcp_servers,omitempty"`
	VaultID     string            `json:"vault_id,omitempty"`
	Attachments []FileResource    `json:"attachments,omitempty"`
	Metadata    map[string]string `json:"metadata"`
	Prompt      string            `json:"prompt"`
	// Leader and QuickCreate say what the bridge owes Multica when the turn
	// ends: a squad leader's delegation, or the issue a quick-create drafted.
	Leader      *LeaderPlan      `json:"leader,omitempty"`
	QuickCreate *QuickCreatePlan `json:"quick_create,omitempty"`
	// PriorSession is the agent's previous session on the issue, continued
	// when it is idle and has the same Fingerprint.
	PriorSession string `json:"prior_session,omitempty"`
	// Fingerprint identifies what a session is created with and cannot change
	// later. It decides session reuse and leaves out the task token.
	Fingerprint string `json:"fingerprint"`
}

// MCPServer is a URL MCP server. Stdio servers are never planned: their env
// would be copied into the sandbox.
type MCPServer struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// FileResource mounts an OMA file into the session.
type FileResource struct {
	FileID    string `json:"file_id"`
	MountPath string `json:"mount_path"`
}

// Metadata keys set on every session the bridge creates.
const (
	MetaTaskID      = "multica_task_id"
	MetaWorkspaceID = "multica_workspace_id"
	MetaIssueID     = "multica_issue_id"
	MetaRequesterID = "multica_requester_id"
	MetaFingerprint = "multica_fingerprint"
)

// AttachmentsDir is where a run's attachments are mounted.
const AttachmentsDir = "/data/attachments"

// BuildPlan computes what a claimed task needs from OMA. It is pure; the
// bridge resolves the TaskContext and executes the plan.
func BuildPlan(task ClaimedTask, conn Connection, agent AgentConfig, tc TaskContext) (SessionPlan, error) {
	if task.ID == "" || task.WorkspaceID == "" {
		return SessionPlan{}, fmt.Errorf("claim has no task or workspace ID")
	}
	kind, err := task.Kind()
	if err != nil {
		return SessionPlan{}, err
	}
	if len(task.RemoteMCPConnections) > 0 || len(task.ConnectedApps) > 0 || len(task.PluginHookTools) > 0 {
		return SessionPlan{}, fmt.Errorf("Multica connected apps and runtime MCP tools are not supported by the Open Managed Agents runtime")
	}
	if task.Agent != nil && task.Agent.hasOverrides() {
		return SessionPlan{}, fmt.Errorf("configure skills, tools and model on the OMA agent; Multica execution overrides are not supported by this runtime")
	}
	if strings.TrimSpace(agent.OMAAgentID) == "" {
		return SessionPlan{}, fmt.Errorf("associate an OMA agent in the Multica agent runtime configuration")
	}
	plan := SessionPlan{
		Agent:        agent.OMAAgentID,
		VaultID:      tc.VaultID,
		PriorSession: task.PriorSessionID,
		Metadata: map[string]string{
			MetaTaskID:      task.ID,
			MetaWorkspaceID: task.WorkspaceID,
		},
	}
	if tc.RequesterID != "" {
		plan.Metadata[MetaRequesterID] = tc.RequesterID
	}
	for _, s := range []MCPServer{{"multica", tc.MulticaMCPURL}, {"git", conn.GitGatewayURL}} {
		if s.URL == "" {
			continue
		}
		u, err := mcpURL(s.URL)
		if err != nil {
			return SessionPlan{}, fmt.Errorf("%s MCP server: %w", s.Name, err)
		}
		plan.MCPServers = append(plan.MCPServers, MCPServer{Name: s.Name, URL: u})
	}
	if err := shapePlan(&plan, task, kind); err != nil {
		return SessionPlan{}, err
	}
	mounted := map[string]bool{}
	for _, f := range tc.Attachments {
		if f.FileID == "" {
			return SessionPlan{}, fmt.Errorf("attachment %q has no OMA file ID", f.Filename)
		}
		path := f.MountPath
		if path == "" {
			path = mountPath(f.Filename, mounted)
		}
		plan.Attachments = append(plan.Attachments, FileResource{FileID: f.FileID, MountPath: path})
	}
	plan.Prompt = prompt(task, tc, plan.MCPServers, plan.Attachments)
	plan.Fingerprint = fingerprint(conn.EnvironmentID, plan)
	plan.Metadata[MetaFingerprint] = plan.Fingerprint
	return plan, nil
}

// fingerprint covers what cannot change on a live session: its environment,
// agent and vault. The MCP servers (updated on a continued session), the task,
// its token, the prompt and attachments stay out, so a follow-up keeps it.
func fingerprint(environmentID string, p SessionPlan) string {
	h := sha256.New()
	fmt.Fprintf(h, "multica-oma-session-v2\x00%s\x00%s\x00%s\n", environmentID, p.Agent, p.VaultID)
	return hex.EncodeToString(h.Sum(nil))
}

func mcpURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Fragment != "" {
		return "", fmt.Errorf("MCP URL must be an http(s) URL without credentials")
	}
	return u.String(), nil
}

// mountPath gives each attachment a unique path under AttachmentsDir.
func mountPath(filename string, used map[string]bool) string {
	name := strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r < 0x20 {
			return '_'
		}
		return r
	}, strings.TrimSpace(filename))
	if name == "" || name == "." || name == ".." {
		name = "attachment"
	}
	ext := path.Ext(name)
	base := strings.TrimSuffix(name, ext)
	candidate := name
	for n := 2; used[candidate]; n++ {
		candidate = fmt.Sprintf("%s-%d%s", base, n, ext)
	}
	used[candidate] = true
	return AttachmentsDir + "/" + candidate
}
