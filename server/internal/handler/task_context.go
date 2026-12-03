package handler

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TaskContext is what GET /api/task-context tells an external service (the git
// gateway, Multica MCP) about one live task: who it runs for and what it may
// touch. Both callers get the same shape.
type TaskContext struct {
	Task      TaskContextTask      `json:"task"`
	Workspace TaskContextWorkspace `json:"workspace"`
	// Requester is the task's accountable human (accountable_user_id): the
	// originator when one exists, else the autopilot rule owner. Null when the
	// task has no attributed human.
	Requester   *TaskContextUser        `json:"requester"`
	Issue       *TaskContextIssue       `json:"issue"`
	ChatSession *TaskContextChatSession `json:"chat_session"`
	// Project is the issue's project, or the chat session's for a chat task.
	Project *TaskContextProject `json:"project"`
	// Repositories are the project's github_repo resources, never the
	// workspace-wide repos a daemon claim falls back to: an external service
	// grants access to exactly these.
	Repositories []TaskContextRepository `json:"repositories"`
}

type TaskContextTask struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

type TaskContextWorkspace struct {
	ID string `json:"id"`
}

type TaskContextUser struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

type TaskContextIssue struct {
	ID         string  `json:"id"`
	Identifier *string `json:"identifier"`
	Title      string  `json:"title"`
}

type TaskContextChatSession struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type TaskContextProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type TaskContextRepository struct {
	URL  string `json:"url"`
	Host string `json:"host"`
	// DefaultBranch is the resource's stored default_branch_hint; null when
	// the user did not give one.
	DefaultBranch *string `json:"default_branch"`
}

// TaskContextServiceKeys are the SHA-256 hashes of the keys that let a
// configured service read the task context of any live task by its id. Such a
// key opens this one endpoint: every other route sends it through Auth, which
// rejects it.
type TaskContextServiceKeys [][sha256.Size]byte

// ParseTaskContextServiceKeys reads MULTICA_TASK_CONTEXT_SERVICE_KEYS: the
// lowercase hex SHA-256 of each service key, comma-separated. An entry that is
// not such a hash is dropped with an error log, so a typo grants nothing.
func ParseTaskContextServiceKeys(raw string) TaskContextServiceKeys {
	var keys TaskContextServiceKeys
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		var sum [sha256.Size]byte
		if n, err := hex.Decode(sum[:], []byte(entry)); err != nil || n != sha256.Size || entry != strings.ToLower(entry) {
			slog.Error("task context: ignoring a service key entry that is not a lowercase hex SHA-256 hash")
			continue
		}
		keys = append(keys, sum)
	}
	return keys
}

// match reports whether presented hashes to a configured key, comparing every
// entry in constant time.
func (keys TaskContextServiceKeys) match(presented string) bool {
	sum := sha256.Sum256([]byte(presented))
	found := 0
	for i := range keys {
		found |= subtle.ConstantTimeCompare(sum[:], keys[i][:])
	}
	return found == 1
}

type taskContextServiceCaller struct{}

// TaskContextAuth admits a request carrying a configured service key, and
// sends every other request through userAuth (the regular Auth middleware).
func TaskContextAuth(keys TaskContextServiceKeys, userAuth func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		viaUserAuth := userAuth(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if presented, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && keys.match(presented) {
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), taskContextServiceCaller{}, true)))
				return
			}
			viaUserAuth.ServeHTTP(w, r)
		})
	}
}

// GetTaskContext answers GET /api/task-context for a task token (its own task;
// a task_id naming another task is refused) or for a service key with
// ?task_id=. Only a dispatched or running task has a context; any other task
// is 404, so neither credential reads finished work.
func (h *Handler) GetTaskContext(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	requested := r.URL.Query().Get("task_id")
	var taskID pgtype.UUID
	boundWorkspaceID := ""

	if service, _ := ctx.Value(taskContextServiceCaller{}).(bool); service {
		if requested == "" {
			writeError(w, http.StatusBadRequest, "task_id is required")
			return
		}
		id, ok := parseUUIDOrBadRequest(w, requested, "task_id")
		if !ok {
			return
		}
		taskID = id
	} else {
		if r.Header.Get("X-Actor-Source") != "task_token" {
			writeError(w, http.StatusForbidden, "task context is only available to a task token or a service key")
			return
		}
		taskID = parseUUID(r.Header.Get("X-Task-ID"))
		if requested != "" {
			id, ok := parseUUIDOrBadRequest(w, requested, "task_id")
			if !ok {
				return
			}
			if id != taskID {
				writeError(w, http.StatusForbidden, "a task token reads only its own task")
				return
			}
		}
		boundWorkspaceID = r.Header.Get("X-Workspace-ID")
	}

	out, err := h.loadTaskContext(ctx, taskID, boundWorkspaceID)
	switch {
	case errors.Is(err, errTaskContextNotFound):
		writeError(w, http.StatusNotFound, "task not found")
	case err != nil:
		slog.Error("task context: load failed", "task_id", uuidToString(taskID), "error", err)
		writeError(w, http.StatusInternalServerError, "failed to load task context")
	default:
		writeJSON(w, http.StatusOK, out)
	}
}

var errTaskContextNotFound = errors.New("task context: no live task")

func (h *Handler) loadTaskContext(ctx context.Context, taskID pgtype.UUID, boundWorkspaceID string) (TaskContext, error) {
	notFound := func(err error) error {
		if errors.Is(err, pgx.ErrNoRows) {
			return errTaskContextNotFound
		}
		return err
	}

	task, err := h.Queries.GetAgentTask(ctx, taskID)
	if err != nil {
		return TaskContext{}, notFound(err)
	}
	if task.Status != "dispatched" && task.Status != "running" {
		return TaskContext{}, errTaskContextNotFound
	}
	agent, err := h.Queries.GetAgent(ctx, task.AgentID)
	if err != nil {
		return TaskContext{}, notFound(err)
	}
	workspaceID := agent.WorkspaceID
	if boundWorkspaceID != "" && uuidToString(workspaceID) != boundWorkspaceID {
		return TaskContext{}, errTaskContextNotFound
	}

	out := TaskContext{
		Task:         TaskContextTask{ID: uuidToString(task.ID), Status: task.Status},
		Workspace:    TaskContextWorkspace{ID: uuidToString(workspaceID)},
		Repositories: []TaskContextRepository{},
	}

	if task.AccountableUserID.Valid {
		user, err := h.Queries.GetUser(ctx, task.AccountableUserID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return TaskContext{}, err
		}
		if err == nil {
			out.Requester = &TaskContextUser{ID: uuidToString(user.ID), Name: user.Name, Email: user.Email}
		}
	}

	var projectID pgtype.UUID
	switch {
	case task.IssueID.Valid:
		issue, err := h.Queries.GetIssueInWorkspace(ctx, db.GetIssueInWorkspaceParams{ID: task.IssueID, WorkspaceID: workspaceID})
		if err != nil {
			return TaskContext{}, notFound(err)
		}
		out.Issue = &TaskContextIssue{
			ID:         uuidToString(issue.ID),
			Identifier: inboxIssueIdentifier(h.getIssuePrefix(ctx, workspaceID), pgtype.Int4{Int32: issue.Number, Valid: true}),
			Title:      issue.Title,
		}
		projectID = issue.ProjectID
	case task.ChatSessionID.Valid:
		cs, err := h.Queries.GetChatSessionInWorkspace(ctx, db.GetChatSessionInWorkspaceParams{ID: task.ChatSessionID, WorkspaceID: workspaceID})
		if err != nil {
			return TaskContext{}, notFound(err)
		}
		out.ChatSession = &TaskContextChatSession{ID: uuidToString(cs.ID), Title: cs.Title}
		// The same visibility rule the chat claim applies to the session's project.
		if projectID, err = h.chatRunProjectID(ctx, cs, task, agent.OwnerID); err != nil {
			return TaskContext{}, err
		}
	}

	if !projectID.Valid {
		return out, nil
	}
	project, err := h.Queries.GetProjectInWorkspace(ctx, db.GetProjectInWorkspaceParams{ID: projectID, WorkspaceID: workspaceID})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return TaskContext{}, err
	}
	out.Project = &TaskContextProject{ID: uuidToString(project.ID), Name: project.Title}

	rows, err := h.Queries.ListProjectResourcesInWorkspace(ctx, db.ListProjectResourcesInWorkspaceParams{ProjectID: project.ID, WorkspaceID: workspaceID})
	if err != nil {
		return TaskContext{}, err
	}
	for _, row := range rows {
		if row.ResourceType != "github_repo" {
			continue
		}
		var ref githubRepoRef
		if json.Unmarshal(row.ResourceRef, &ref) != nil || ref.URL == "" {
			continue
		}
		repo := TaskContextRepository{URL: ref.URL, Host: gitRepoHost(ref.URL)}
		if ref.DefaultBranchHint != "" {
			branch := ref.DefaultBranchHint
			repo.DefaultBranch = &branch
		}
		out.Repositories = append(out.Repositories, repo)
	}
	return out, nil
}

// gitRepoHost returns the host of a URL isValidGitRepoURL accepts: a URL with
// a scheme, or scp-like [user@]host:path.
func gitRepoHost(s string) string {
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		return u.Hostname()
	}
	host, _, _ := strings.Cut(s, ":")
	if _, after, found := strings.Cut(host, "@"); found {
		host = after
	}
	return host
}
