package omaruntime

import (
	"fmt"
	"strings"
)

// Names of the MCP servers a run's session carries.
const (
	multicaServer = "multica"
	gitServer     = "git"
)

// prompt is the run's first message. It holds no credential; the agent's
// Multica and git tools get theirs from the issue's vault, outside the sandbox.
func prompt(t ClaimedTask, tc TaskContext, servers []MCPServer, attachments []FileResource) string {
	var p strings.Builder
	p.WriteString("Complete the following Multica issue. Return a final summary including code changes, tests and merge request links when available.\n")
	if t.PriorSessionID != "" {
		p.WriteString("This is a follow-up on the same issue. If the earlier conversation is not in your context, rely on the issue and comments below.\n")
	}
	p.WriteString(environmentNotes(t, servers))
	// The run ID makes every run's prompt unique, which is how a continued
	// session's history tells this run's events from earlier ones.
	fmt.Fprintf(&p, "\nRun: %s\nIssue: %s\n\n%s\n\n%s\n", t.ID, t.IssueIdentifier, tc.IssueTitle, tc.IssueDescription)
	if t.Agent != nil && t.Agent.Instructions != "" {
		fmt.Fprintf(&p, "\nAgent instructions:\n%s\n", t.Agent.Instructions)
	}
	if t.WorkspaceContext != "" {
		fmt.Fprintf(&p, "\nWorkspace context:\n%s\n", t.WorkspaceContext)
	}
	if t.ProjectTitle != "" || t.ProjectDescription != "" {
		fmt.Fprintf(&p, "\nProject:\n%s\n%s\n", t.ProjectTitle, t.ProjectDescription)
	}
	if t.HandoffNote != "" {
		fmt.Fprintf(&p, "\nHandoff:\n%s\n", t.HandoffNote)
	}
	for _, c := range t.CoalescedComments {
		fmt.Fprintf(&p, "\nComment by %s:\n%s\n", c.AuthorName, c.Content)
	}
	if t.TriggerCommentContent != "" {
		fmt.Fprintf(&p, "\nTriggering comment by %s:\n%s\n", t.TriggerAuthorName, t.TriggerCommentContent)
	}
	if len(attachments) > 0 || len(tc.UnavailableAttachments) > 0 {
		p.WriteString("\nAttachments:\n")
		for _, a := range attachments {
			fmt.Fprintf(&p, "- %s\n", a.MountPath)
		}
		for _, name := range tc.UnavailableAttachments {
			fmt.Fprintf(&p, "- %s: not available in this session\n", name)
		}
	}
	return p.String()
}

// environmentNotes tells the agent what this sandbox lacks and what replaces
// it: Multica through MCP tools instead of the multica CLI, repositories
// cloned with git instead of checked out, merge requests through the git
// gateway's tools. Each part appears only when its server is attached.
func environmentNotes(t ClaimedTask, servers []MCPServer) string {
	has := map[string]bool{}
	for _, s := range servers {
		has[s.Name] = true
	}
	var n strings.Builder
	n.WriteString("\nHow this environment differs from a developer machine:\n")
	if has[multicaServer] {
		n.WriteString("- There is no `multica` command and no Multica login here. The MCP server `" + multicaServer + "` offers every Multica command as a tool, named like the command with underscores: `multica issue comment add` is the tool `issue_comment_add`, `multica issue get` is `issue_get`, `multica project resource list` is `project_resource_list`. Positional arguments go in the tool's `args` list, flags are named arguments. Where an instruction or skill tells you to run a `multica` command, call the tool of that name instead.\n")
		n.WriteString("- To attach a file to an issue or a comment, write it directly in `/mnt/session/outputs/` and call the tool `attachment_upload` with that path, the target (`issue` or `comment`) and the target's ID; a .zip or .skill archive there can be imported with `skill_import_path`. The file is uploaded when your turn ends, so finish writing it first. Attachments of the issue are mounted under `/data/attachments/`; `attachment_download` reads one inline when it is small.\n")
	} else {
		n.WriteString("- There is no `multica` command and no Multica login here, and no Multica tools are attached; report your result in your final message.\n")
	}
	n.WriteString("- No repository is checked out. Find the issue's repositories with the project resource tools (`project_resource_list` for the issue's project), or use a repository URL the issue or its comments give. Clone with plain `git clone <url>` using that URL as it is: git hosts are reached through the company's git gateway, so no username, token or login is needed or available, and a repository outside this issue's project is refused.\n")
	identifier := t.IssueIdentifier
	if identifier == "" {
		identifier = "<issue identifier>"
	}
	fmt.Fprintf(&n, "- Push only branches named `multica/%s-<short-slug>` (slug: a few lowercase words joined by hyphens), for example `multica/%s-fix-login-redirect`. Pushes to any other branch or tag, and deletions, are refused.\n", identifier, identifier)
	if has[gitServer] {
		n.WriteString("- Open merge requests with the tools of the MCP server `" + gitServer + "`, and list each one in your final summary.\n")
	} else {
		n.WriteString("- No merge request tool is attached: name the pushed branch in your final summary.\n")
	}
	return n.String()
}
