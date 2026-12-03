package omaruntime

import (
	"encoding/json"
	"fmt"
	"strings"
)

// TaskKind is what a claimed task asks of the agent. It decides how the task
// is planned, prompted and delivered.
type TaskKind string

const (
	// KindIssue runs an issue and ends with the agent's own tool calls.
	KindIssue TaskKind = "issue"
	// KindLeader is a squad leader's turn on an issue. The agent states its
	// delegation in a header; the bridge posts it (see leader.go).
	KindLeader TaskKind = "leader"
	// KindChat answers one chat message; the final message is the reply.
	KindChat TaskKind = "chat"
	// KindQuickCreate drafts an issue; the bridge creates it (see quickcreate.go).
	KindQuickCreate TaskKind = "quick_create"
)

// TurnClaim holds the claim fields only chat, squad leader and quick-create
// tasks carry. It is embedded in ClaimedTask so its JSON stays flat.
type TurnClaim struct {
	ChatMessage     string `json:"chat_message,omitempty"`
	ChatChannelType string `json:"chat_channel_type,omitempty"`
	ChatType        string `json:"chat_type,omitempty"`
	// ChatAttachments are named in the prompt as unavailable until the
	// runtime can mount them.
	ChatAttachments  []ClaimedAttachment `json:"chat_message_attachments,omitempty"`
	TriggerCommentID string              `json:"trigger_comment_id,omitempty"`

	QuickCreatePrompt        string          `json:"quick_create_prompt,omitempty"`
	QuickCreatePriority      string          `json:"quick_create_priority,omitempty"`
	QuickCreateDueDate       string          `json:"quick_create_due_date,omitempty"`
	QuickCreateAttachmentIDs []string        `json:"quick_create_attachment_ids,omitempty"`
	QuickCreateSourceContext json.RawMessage `json:"quick_create_source_context,omitempty"`
	ProjectID                string          `json:"project_id,omitempty"`
	ParentIssueID            string          `json:"parent_issue_id,omitempty"`
	SquadID                  string          `json:"squad_id,omitempty"`
}

// ClaimedAttachment is an attachment of a chat message.
type ClaimedAttachment struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
}

// Kind classifies a claimed task, or refuses one the runtime cannot run
// (an autopilot run, a leader task without an issue).
func (t ClaimedTask) Kind() (TaskKind, error) {
	chat := t.ChatSessionID != ""
	quick := !chat && t.IssueID == "" && t.QuickCreatePrompt != ""
	if (t.IssueID != "") == (chat || quick) || t.IsLeaderTask && t.IssueID == "" {
		return "", fmt.Errorf("the Open Managed Agents runtime runs issue, squad leader, chat and quick-create tasks only")
	}
	switch {
	case chat:
		return KindChat, nil
	case quick:
		return KindQuickCreate, nil
	case t.IsLeaderTask:
		return KindLeader, nil
	}
	return KindIssue, nil
}

// MetaChatSessionID is the session metadata key of a chat turn's session.
const MetaChatSessionID = "multica_chat_session_id"

// LeaderPlan is what delivering a squad leader's turn needs from the claim.
type LeaderPlan struct {
	IssueID string `json:"issue_id"`
	// TriggerCommentID is the comment the delegation answers in its thread.
	TriggerCommentID string `json:"trigger_comment_id,omitempty"`
}

// QuickCreatePlan holds the modal's selections, which the created issue keeps.
type QuickCreatePlan struct {
	Priority      string `json:"priority,omitempty"`
	DueDate       string `json:"due_date,omitempty"`
	ProjectID     string `json:"project_id,omitempty"`
	ParentIssueID string `json:"parent_issue_id,omitempty"`
	AssigneeType  string `json:"assignee_type,omitempty"`
	AssigneeID    string `json:"assignee_id,omitempty"`
}

// needsTicket reports whether delivering the plan's result writes to Multica
// as the task, so the bridge must hold the task token until then.
func (p SessionPlan) needsTicket() bool { return p.Leader != nil || p.QuickCreate != nil }

// shapePlan sets what differs by kind: the metadata that names the task's
// subject and the delivery the bridge owes Multica. A quick-create task has
// no tools: it only drafts, so it gets no MCP servers.
func shapePlan(plan *SessionPlan, task ClaimedTask, kind TaskKind) error {
	switch kind {
	case KindIssue, KindLeader:
		plan.Metadata[MetaIssueID] = task.IssueID
	case KindChat:
		plan.Metadata[MetaChatSessionID] = task.ChatSessionID
	case KindQuickCreate:
		if len(task.QuickCreateAttachmentIDs) > 0 {
			return fmt.Errorf("attachments are not supported by the Open Managed Agents runtime yet; create the issue without them")
		}
		plan.MCPServers = nil
		q := &QuickCreatePlan{
			Priority: task.QuickCreatePriority, DueDate: task.QuickCreateDueDate,
			ProjectID: task.ProjectID, ParentIssueID: task.ParentIssueID,
		}
		switch {
		case task.SquadID != "":
			q.AssigneeType, q.AssigneeID = "squad", task.SquadID
		case task.Agent != nil && task.Agent.ID != "":
			q.AssigneeType, q.AssigneeID = "agent", task.Agent.ID
		}
		plan.QuickCreate = q
	}
	if kind == KindLeader {
		plan.Leader = &LeaderPlan{IssueID: task.IssueID, TriggerCommentID: task.TriggerCommentID}
	}
	return nil
}

// vaultLabel names a task's vault and tags it in OMA: per issue, or per chat
// session. The subject's earlier session finds the vault again.
func vaultLabel(t *ClaimedTask) (name string, metadata map[string]string) {
	metadata = map[string]string{MetaWorkspaceID: t.WorkspaceID}
	if t.ChatSessionID != "" {
		metadata[MetaChatSessionID] = t.ChatSessionID
		return "Multica chat " + t.ChatSessionID, metadata
	}
	metadata[MetaIssueID] = t.IssueID
	return "Multica " + firstNonEmpty(t.IssueIdentifier, t.IssueID), metadata
}

// turnIntro opens a task's prompt: what the agent is asked to do and how this
// environment differs from the one its instructions assume.
func turnIntro(t ClaimedTask, servers []MCPServer) string {
	kind, _ := t.Kind()
	has := serverSet(servers)
	var p strings.Builder
	switch kind {
	case KindChat:
		p.WriteString("You are chatting with a user of a Multica workspace. Reply directly to their message; your final message is shown to them as your reply.\n")
		p.WriteString(chatAudience(t.ChatChannelType, t.ChatType))
		if t.PriorSessionID != "" {
			p.WriteString("This continues an earlier conversation. If it is not in your context, answer from the message below.\n")
		}
		p.WriteString("\nHow this environment differs from a developer machine:\n")
		p.WriteString(multicaToolsNote(has[multicaServer]))
		p.WriteString(cloneNote("chat"))
		p.WriteString("- A chat has no issue and so no branch to push to: use repositories to read.\n")
	case KindLeader:
		p.WriteString("You lead a Multica squad on the following issue. Follow the Squad Operating Protocol in your agent instructions: coordinate, do not do the work yourself.\n")
		if t.PriorSessionID != "" {
			p.WriteString("This is a follow-up on the same issue. If the earlier conversation is not in your context, rely on the issue and comments below.\n")
		}
		p.WriteString("\nHow this environment differs from a developer machine:\n")
		p.WriteString(multicaToolsNote(has[multicaServer]))
	default:
		p.WriteString("Complete the following Multica issue. Return a final summary including code changes, tests and merge request links when available.\n")
		if t.PriorSessionID != "" {
			p.WriteString("This is a follow-up on the same issue. If the earlier conversation is not in your context, rely on the issue and comments below.\n")
		}
		p.WriteString(environmentNotes(t, servers))
	}
	return p.String()
}

// turnSubject is what the task is about: the issue, or the user's message.
// Its run ID makes every run's prompt unique, which is how a continued
// session's history tells this run's events from earlier ones.
func turnSubject(t ClaimedTask, tc TaskContext) string {
	if t.ChatSessionID != "" {
		return fmt.Sprintf("\nRun: %s\n\nUser message:\n%s\n", t.ID, t.ChatMessage)
	}
	return fmt.Sprintf("\nRun: %s\nIssue: %s\n\n%s\n\n%s\n", t.ID, t.IssueIdentifier, tc.IssueTitle, tc.IssueDescription)
}

// turnOutro closes a task's prompt: the files a chat message carried that the
// agent cannot open yet, and a leader's header contract.
func turnOutro(t ClaimedTask, servers []MCPServer) string {
	var p strings.Builder
	if len(t.ChatAttachments) > 0 {
		p.WriteString("\nThe user attached files this runtime cannot give you yet, so tell them if the reply depends on them:\n")
		for _, a := range t.ChatAttachments {
			fmt.Fprintf(&p, "- %s\n", strings.Map(func(r rune) rune {
				if r < 0x20 {
					return ' '
				}
				return r
			}, a.Filename))
		}
	}
	if t.IsLeaderTask {
		p.WriteString(leaderNote(serverSet(servers)[multicaServer]))
	}
	return p.String()
}

func serverSet(servers []MCPServer) map[string]bool {
	has := map[string]bool{}
	for _, s := range servers {
		has[s.Name] = true
	}
	return has
}

// chatAudience tells the agent who else reads its reply: a group reply is not
// private to its sender, and a channel chat of unknown type never defaults to
// private. It mirrors the local daemon's line.
func chatAudience(channelType, chatType string) string {
	switch {
	case chatType == "group":
		return "Audience: group room; not private; unseen members may read replies.\n"
	case chatType == "p2p" || channelType == "":
		return "Audience: direct room.\n"
	default:
		return "Audience: unknown.\n"
	}
}
