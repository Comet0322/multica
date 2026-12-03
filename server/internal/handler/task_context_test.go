package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

const taskContextServiceKey = "tcs_handler_test_key"

// taskContextRoute is GET /api/task-context wired as the router wires it.
func taskContextRoute() http.HandlerFunc {
	sum := sha256.Sum256([]byte(taskContextServiceKey))
	keys := ParseTaskContextServiceKeys("0000000000000000000000000000000000000000000000000000000000000000," + hex.EncodeToString(sum[:]))
	return TaskContextAuth(keys, middleware.Auth(testHandler.Queries, nil, nil, nil))(http.HandlerFunc(testHandler.GetTaskContext)).ServeHTTP
}

func taskContextRequest(ticket, taskID string) *http.Request {
	path := "/api/task-context"
	if taskID != "" {
		path += "?task_id=" + taskID
	}
	return testutil.WithHeaders(testutil.JSONRequest(http.MethodGet, path, nil), "Authorization", "Bearer "+ticket)
}

type taskContextFixture struct {
	agentID, runtimeID, requesterID, requesterEmail string
}

func newTaskContextFixture(t *testing.T) taskContextFixture {
	t.Helper()
	runtimeID := dbfx.Runtime(t, "Task context runtime")
	email := "task-context-" + uuid.NewString() + "@example.test"
	return taskContextFixture{
		runtimeID:      runtimeID,
		agentID:        dbfx.Agent(t, "Task context agent", runtimeID),
		requesterID:    dbfx.User(t, "Task Context Requester", email),
		requesterEmail: email,
	}
}

// task queues a live task and returns its id with a task token bound to it.
func (f taskContextFixture) task(t *testing.T, cols testutil.Cols) (string, string) {
	t.Helper()
	cols["runtime_id"] = f.runtimeID
	if _, ok := cols["status"]; !ok {
		cols["status"] = "running"
	}
	cols["accountable_user_id"] = f.requesterID
	taskID := dbfx.Task(t, f.agentID, cols)
	return taskID, inboxTaskCredential(t, taskID, f.agentID, testWorkspaceID, testUserID)
}

func issueIdentifier(t *testing.T, issueID string) string {
	t.Helper()
	var number int
	dbfx.QueryRow(t, `SELECT number FROM issue WHERE id = $1`, issueID).Scan(&number)
	return fmt.Sprintf("HAN-%d", number)
}

func repoResource(t *testing.T, projectID, ref string) {
	t.Helper()
	dbfx.Insert(t, "project_resource", testutil.Cols{
		"project_id": projectID, "workspace_id": testWorkspaceID, "resource_type": "github_repo", "resource_ref": ref,
	})
}

func TestTaskContextFullContextIsTheSameForTaskTokenAndServiceKey(t *testing.T) {
	f := newTaskContextFixture(t)
	projectID := dbfx.Project(t, "Gateway project")
	repoResource(t, projectID, `{"url":"https://gitlab.example/group/repo.git","default_branch_hint":"main"}`)
	repoResource(t, projectID, `{"url":"git@dev.azure.example:v3/org/proj/repo"}`)
	dbfx.Insert(t, "project_resource", testutil.Cols{
		"project_id": projectID, "workspace_id": testWorkspaceID, "resource_type": "local_directory",
		"resource_ref": `{"local_path":"/home/someone/repo","daemon_id":"d1"}`, "position": 2,
	})
	issueID := dbfx.Issue(t, "Ship the gateway", testutil.Cols{"project_id": projectID})
	taskID, ticket := f.task(t, testutil.Cols{"issue_id": issueID})

	main := "main"
	identifier := issueIdentifier(t, issueID)
	want := TaskContext{
		Task:        TaskContextTask{ID: taskID, Status: "running"},
		Workspace:   TaskContextWorkspace{ID: testWorkspaceID},
		Requester:   &TaskContextUser{ID: f.requesterID, Name: "Task Context Requester", Email: f.requesterEmail},
		Issue:       &TaskContextIssue{ID: issueID, Identifier: &identifier, Title: "Ship the gateway"},
		ChatSession: nil,
		Project:     &TaskContextProject{ID: projectID, Name: "Gateway project"},
		Repositories: []TaskContextRepository{
			{URL: "https://gitlab.example/group/repo.git", Host: "gitlab.example", DefaultBranch: &main},
			{URL: "git@dev.azure.example:v3/org/proj/repo", Host: "dev.azure.example"},
		},
	}

	for _, tc := range []struct{ name, ticket, taskID string }{
		{"task token", ticket, ""},
		{"task token naming its own task", ticket, taskID},
		{"service key", taskContextServiceKey, taskID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got TaskContext
			testutil.Call(t, taskContextRoute(), taskContextRequest(tc.ticket, tc.taskID)).Want(http.StatusOK).JSON(&got)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("task context:\n got %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestTaskContextWithoutProjectOrRepositories(t *testing.T) {
	f := newTaskContextFixture(t)
	bareProject := dbfx.Project(t, "Project without repos")

	for _, tc := range []struct {
		name        string
		projectID   string
		wantProject string
	}{
		{"issue without project", "", "null"},
		{"project without repositories", bareProject, fmt.Sprintf(`{"id":%q,"name":"Project without repos"}`, bareProject)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cols := testutil.Cols{}
			if tc.projectID != "" {
				cols["project_id"] = tc.projectID
			}
			issueID := dbfx.Issue(t, tc.name, cols)
			_, ticket := f.task(t, testutil.Cols{"issue_id": issueID})

			body := testutil.Call(t, taskContextRoute(), taskContextRequest(ticket, "")).Want(http.StatusOK).Map()
			if got := mustJSON(t, body["project"]); got != tc.wantProject {
				t.Fatalf("project = %s, want %s", got, tc.wantProject)
			}
			if got := mustJSON(t, body["repositories"]); got != "[]" {
				t.Fatalf("repositories = %s, want []", got)
			}
		})
	}
}

func TestTaskContextChatTask(t *testing.T) {
	f := newTaskContextFixture(t)
	projectID := dbfx.Project(t, "Chat project")
	repoResource(t, projectID, `{"url":"https://gitlab.example/group/chat.git"}`)
	sessionID := dbfx.ChatSession(t, f.agentID, testutil.Cols{"title": "Ask about the gateway", "project_id": projectID})
	_, ticket := f.task(t, testutil.Cols{"chat_session_id": sessionID})

	var got TaskContext
	testutil.Call(t, taskContextRoute(), taskContextRequest(ticket, "")).Want(http.StatusOK).JSON(&got)
	if got.Issue != nil || got.ChatSession == nil || *got.ChatSession != (TaskContextChatSession{ID: sessionID, Title: "Ask about the gateway"}) {
		t.Fatalf("issue = %+v, chat session = %+v", got.Issue, got.ChatSession)
	}
	wantRepos := []TaskContextRepository{{URL: "https://gitlab.example/group/chat.git", Host: "gitlab.example"}}
	if got.Project == nil || got.Project.ID != projectID || !reflect.DeepEqual(got.Repositories, wantRepos) {
		t.Fatalf("project = %+v, repositories = %+v", got.Project, got.Repositories)
	}
}

func TestTaskContextRefusals(t *testing.T) {
	f := newTaskContextFixture(t)
	issueID := dbfx.Issue(t, "Refusals")
	taskID, ticket := f.task(t, testutil.Cols{"issue_id": issueID})
	otherTaskID, _ := f.task(t, testutil.Cols{"issue_id": issueID})

	finishedID, finishedTicket := f.task(t, testutil.Cols{"issue_id": issueID})
	if err := testHandler.Queries.DeleteTaskTokensByTask(context.Background(), parseUUID(finishedID)); err != nil {
		t.Fatal(err)
	}
	dbfx.Exec(t, `UPDATE agent_task_queue SET status = 'completed', completed_at = now() WHERE id = $1`, finishedID)

	// A token whose task's agent lives in another workspace than the one the
	// token is bound to describes nothing.
	foreignWorkspace := dbfx.Workspace(t, "Task context foreign", "task-context-"+uuid.NewString())
	misboundTicket := inboxTaskCredential(t, taskID, f.agentID, foreignWorkspace, testUserID)

	pat := "mul_" + uuid.NewString()
	dbfx.Insert(t, "personal_access_token", testutil.Cols{"user_id": testUserID, "name": "Task context test", "token_hash": auth.HashToken(pat), "token_prefix": pat[:12]})
	login, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sub": testUserID, "exp": time.Now().Add(time.Hour).Unix()}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, ticket, taskID string
		want                 int
	}{
		{"token of a finished task", finishedTicket, "", http.StatusUnauthorized},
		{"personal access token", pat, "", http.StatusForbidden},
		{"login session", login, "", http.StatusForbidden},
		{"task token naming another task", ticket, otherTaskID, http.StatusForbidden},
		{"task token bound to another workspace", misboundTicket, "", http.StatusNotFound},
		{"service key without task_id", taskContextServiceKey, "", http.StatusBadRequest},
		{"service key with an unknown task", taskContextServiceKey, uuid.NewString(), http.StatusNotFound},
		{"service key with a finished task", taskContextServiceKey, finishedID, http.StatusNotFound},
		{"unconfigured key", "tcs_not_configured", taskID, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testutil.Call(t, taskContextRoute(), taskContextRequest(tc.ticket, tc.taskID)).Want(tc.want)
		})
	}

	t.Run("service key on another route", func(t *testing.T) {
		me := middleware.Auth(testHandler.Queries, nil, nil, nil)(http.HandlerFunc(testHandler.GetMe)).ServeHTTP
		testutil.Call(t, me, testutil.WithHeaders(testutil.JSONRequest(http.MethodGet, "/api/me", nil),
			"Authorization", "Bearer "+taskContextServiceKey)).Want(http.StatusUnauthorized)
	})
}

func TestParseTaskContextServiceKeysAcceptsOnlyLowercaseSHA256Hex(t *testing.T) {
	sum := sha256.Sum256([]byte(taskContextServiceKey))
	lower := hex.EncodeToString(sum[:])
	keys := ParseTaskContextServiceKeys(" not-hex , " + strings.ToUpper(lower) + ",abcd, " + lower + " ,")
	if len(keys) != 1 || !keys.match(taskContextServiceKey) || keys.match("tcs_other") {
		t.Fatalf("keys = %x, want only the lowercase hash of the test key", keys)
	}
}
