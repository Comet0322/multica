package omaruntime

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ClaimedTask is the part of Multica's claim payload the runtime reads. Keep
// this HTTP boundary independent of the local daemon and its CLI.
type ClaimedTask struct {
	TurnClaim
	ID                    string            `json:"id"`
	RuntimeID             string            `json:"runtime_id"`
	WorkspaceID           string            `json:"workspace_id"`
	IssueID               string            `json:"issue_id"`
	ChatSessionID         string            `json:"chat_session_id,omitempty"`
	IsLeaderTask          bool              `json:"is_leader_task,omitempty"`
	AuthTicket            string            `json:"auth_token,omitempty"`
	RemoteMCPConnections  []json.RawMessage `json:"remote_mcp_connections,omitempty"`
	ConnectedApps         []json.RawMessage `json:"connected_apps,omitempty"`
	PluginHookTools       []json.RawMessage `json:"plugin_hook_tools,omitempty"`
	Agent                 *ClaimedAgent     `json:"agent,omitempty"`
	PriorSessionID        string            `json:"prior_session_id,omitempty"`
	TriggerCommentID      string            `json:"trigger_comment_id,omitempty"`
	IssueIdentifier       string            `json:"issue_identifier,omitempty"`
	WorkspaceContext      string            `json:"workspace_context,omitempty"`
	ProjectTitle          string            `json:"project_title,omitempty"`
	ProjectDescription    string            `json:"project_description,omitempty"`
	HandoffNote           string            `json:"handoff_note,omitempty"`
	CoalescedComments     []ClaimedComment  `json:"coalesced_comments,omitempty"`
	TriggerCommentContent string            `json:"trigger_comment_content,omitempty"`
	TriggerAuthorName     string            `json:"trigger_author_name,omitempty"`
}

type ClaimedAgent struct {
	ID            string            `json:"id,omitempty"`
	Instructions  string            `json:"instructions"`
	Skills        []ClaimedSkill    `json:"skills,omitempty"`
	SkillRefs     []json.RawMessage `json:"skill_refs,omitempty"`
	CustomEnv     map[string]string `json:"custom_env,omitempty"`
	CustomArgs    []string          `json:"custom_args,omitempty"`
	McpConfig     json.RawMessage   `json:"mcp_config,omitempty"`
	Model         string            `json:"model,omitempty"`
	ThinkingLevel string            `json:"thinking_level,omitempty"`
	ServiceTier   string            `json:"service_tier,omitempty"`
	RuntimeConfig json.RawMessage   `json:"runtime_config,omitempty"`
}

// ClaimedSkill is a skill of the agent as the claim carries it in full. A
// built-in skill the server ships has no ID.
type ClaimedSkill struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Description string             `json:"description,omitempty"`
	Content     string             `json:"content"`
	Files       []ClaimedSkillFile `json:"files,omitempty"`
}

type ClaimedSkillFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type ClaimedComment struct {
	AuthorName string `json:"author_name"`
	Content    string `json:"content"`
}

// AgentSettings are the Multica agent settings that name something a local
// agent CLI takes, which OMA's sandbox cannot honour. Skills, model and
// thinking level are not here: they reach the session.
type AgentSettings struct {
	CustomEnv, CustomArgs int
	// MCPConfig is the agent's own MCP configuration, workspace servers
	// bound to it included.
	MCPConfig json.RawMessage
	// MCPServers counts the workspace MCP servers bound to the agent, which
	// a claim folds into MCPConfig.
	MCPServers  int
	ServiceTier string
}

// Refusal names the first setting the runtime cannot honour and what to do,
// or is nil. The message is the one a save shows and a run fails with.
func (s AgentSettings) Refusal() error {
	if s.CustomEnv > 0 {
		return fmt.Errorf("custom environment variables are not supported by Open Managed Agents: the sandbox takes no per-agent environment, and a value there would be a credential in the sandbox; remove them from this agent")
	}
	if s.CustomArgs > 0 {
		return fmt.Errorf("custom arguments are not supported by Open Managed Agents: they are command-line flags of a local agent CLI, and the OMA agent chooses its own harness; remove them from this agent")
	}
	if mcp := strings.TrimSpace(string(s.MCPConfig)); s.MCPServers > 0 || mcp != "" && mcp != "null" && mcp != "{}" {
		return fmt.Errorf("per-agent MCP configuration is not supported by Open Managed Agents: its sessions take only the URL MCP servers the runtime attaches (Multica and the git gateway); remove the MCP configuration and any workspace MCP servers from this agent")
	}
	if s.ServiceTier != "" {
		return fmt.Errorf("service tier is not supported by Open Managed Agents: it is a Codex setting; clear it on this agent")
	}
	return nil
}

// settings reads what the claim carries of an agent's CLI-only settings.
func (a *ClaimedAgent) settings() AgentSettings {
	return AgentSettings{CustomEnv: len(a.CustomEnv), CustomArgs: len(a.CustomArgs), MCPConfig: a.McpConfig, ServiceTier: a.ServiceTier}
}
