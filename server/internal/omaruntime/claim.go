package omaruntime

import "encoding/json"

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

type ClaimedSkill struct {
	ID string `json:"id"`
}

type ClaimedComment struct {
	AuthorName string `json:"author_name"`
	Content    string `json:"content"`
}

// hasOverrides reports Multica execution settings the runtime cannot honour
// yet. Built-in platform skills have no ID and are not overrides.
func (a *ClaimedAgent) hasOverrides() bool {
	for _, s := range a.Skills {
		if s.ID != "" {
			return true
		}
	}
	mcp := string(a.McpConfig)
	return len(a.SkillRefs) > 0 || len(a.CustomEnv) > 0 || len(a.CustomArgs) > 0 ||
		(mcp != "" && mcp != "null" && mcp != "{}") ||
		a.Model != "" || a.ThinkingLevel != "" || a.ServiceTier != ""
}
