//go:build omaintegration

package omaruntime

// Runs the package against a real OMA. Needs an OMA environment and an agent
// that can answer without tools and run bash:
//
//	OMA_LIVE_BASE_URL=http://127.0.0.1:8787/v1 OMA_LIVE_KEY_FILE=<file with the API key> \
//	OMA_LIVE_ENVIRONMENT_ID=env_... OMA_LIVE_AGENT_ID=agent_... \
//	[OMA_LIVE_RECORD=1] go test -tags omaintegration -run TestLive -v ./internal/omaruntime
//
// OMA_LIVE_RECORD=1 rewrites the testdata fixtures from this run.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

type live struct {
	t       *testing.T
	conn    Connection
	agent   AgentConfig
	journal *memJournal
}

func newLive(t *testing.T) *live {
	base, keyFile, env, agent := os.Getenv("OMA_LIVE_BASE_URL"), os.Getenv("OMA_LIVE_KEY_FILE"), os.Getenv("OMA_LIVE_ENVIRONMENT_ID"), os.Getenv("OMA_LIVE_AGENT_ID")
	if base == "" || keyFile == "" || env == "" || agent == "" {
		t.Skip("OMA_LIVE_BASE_URL, OMA_LIVE_KEY_FILE, OMA_LIVE_ENVIRONMENT_ID and OMA_LIVE_AGENT_ID are required")
	}
	raw, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	return &live{t: t, conn: Connection{BaseURL: base, APITicket: strings.TrimSpace(string(raw)), EnvironmentID: env, MaxConcurrency: 2}, agent: AgentConfig{OMAAgentID: agent}, journal: &memJournal{}}
}

// open reopens Sessions from the journal, as a restarted bridge would.
func (l *live) open() *Sessions {
	s, err := Open(context.Background(), l.conn, l.journal.load, l.journal.store, Options{})
	if err != nil {
		l.t.Fatal(err)
	}
	return s
}

func (l *live) plan(task ClaimedTask, title, description string) SessionPlan {
	plan, err := BuildPlan(task, l.conn, l.agent, TaskContext{IssueTitle: title, IssueDescription: description, RequesterID: "live-test"})
	if err != nil {
		l.t.Fatal(err)
	}
	return plan
}

func liveTask(prior string) ClaimedTask {
	id := uuid.NewString()
	return ClaimedTask{ID: id, WorkspaceID: "00000000-0000-4000-8000-00000000f00d", IssueID: "live-issue", IssueIdentifier: "LIVE-1", AuthTicket: "mat_" + id, PriorSessionID: prior}
}

// drive advances the run, restarting Sessions before every step, until it
// finishes or until stop says so. It returns the reported messages.
func (l *live) drive(taskID string, stop func([]Message) bool) []Message {
	var messages []Message
	report := func(_ context.Context, m Message) error {
		messages = append(messages, m)
		l.t.Logf("  message %d %s %s%s%s", m.Seq, m.Type, m.Tool, oneLine(m.Content), oneLine(m.Output))
		return nil
	}
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		s := l.open()
		r := s.j.find(taskID)
		if err := s.Advance(context.Background(), r, report); err != nil {
			l.t.Logf("  advance: %v (retrying)", err)
		}
		if r.State == RunFinished || (stop != nil && stop(messages)) {
			return messages
		}
		time.Sleep(time.Second)
	}
	l.t.Fatalf("task %s did not finish", taskID)
	return nil
}

func oneLine(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 80 {
		s = s[:80] + "..."
	}
	return " " + s
}

func TestLiveSessionLifecycle(t *testing.T) {
	l := newLive(t)
	ctx := context.Background()
	s := l.open()
	if err := s.Client().CheckEnvironment(ctx, l.conn.EnvironmentID); err != nil {
		t.Fatal(err)
	}
	if err := s.Client().CheckAgent(ctx, l.agent.OMAAgentID); err != nil {
		t.Fatal(err)
	}

	t.Log("1. issue run: create from the plan, read events to end_turn")
	first := liveTask("")
	plan1 := l.plan(first, "Say pong", "Use no tools. Reply with exactly the word pong.")
	r1, err := s.Start(first.ID, plan1)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	l.drive(first.ID, nil)
	r1 = l.open().j.find(first.ID)
	t.Logf("  session %s state %s completed %v output %q after %s", r1.SessionID, r1.State, r1.Completed(), r1.Output, time.Since(start).Round(time.Millisecond))
	if !r1.Completed() || !strings.Contains(strings.ToLower(r1.Output), "pong") || r1.Continued {
		t.Fatalf("issue run = %+v", r1)
	}
	if err := l.open().Done(r1); err != nil {
		t.Fatal(err)
	}

	t.Log("2. comment follow-up: new task token, same fingerprint, the prior session continues")
	second := liveTask(r1.SessionID)
	second.TriggerAuthorName, second.TriggerCommentContent = "Reviewer", "Now use your bash tool to run: echo follow-up-ok. Then reply done."
	plan2 := l.plan(second, "Say pong", "Use no tools. Reply with exactly the word pong.")
	if plan2.Fingerprint != plan1.Fingerprint {
		t.Fatalf("fingerprint changed with only the task and its token: %s != %s", plan2.Fingerprint, plan1.Fingerprint)
	}
	s = l.open()
	if _, err := s.Start(second.ID, plan2); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	messages := l.drive(second.ID, nil)
	r2 := l.open().j.find(second.ID)
	t.Logf("  session %s continued %v completed %v output %q after %s", r2.SessionID, r2.Continued, r2.Completed(), r2.Output, time.Since(start).Round(time.Millisecond))
	if !r2.Completed() || !r2.Continued || r2.SessionID != r1.SessionID {
		t.Fatalf("follow-up = %+v", r2)
	}
	if !hasToolResult(messages, "follow-up-ok") {
		t.Fatalf("follow-up messages lack the bash result: %+v", messages)
	}
	if err := l.open().Done(r2); err != nil {
		t.Fatal(err)
	}

	t.Log("3. lost create: the session made before the answer was lost is reattached, not recreated")
	lost := liveTask("")
	plan4 := l.plan(lost, "Say pong", "Use no tools. Reply with exactly the word pong.")
	s = l.open()
	r4, err := s.Start(lost.ID, plan4)
	if err != nil {
		t.Fatal(err)
	}
	var made struct {
		ID string `json:"id"`
	}
	r4.CreateAttemptAt = time.Now()
	if err := s.client.call(ctx, http.MethodPost, "/sessions", s.createRequest(r4), &made); err != nil {
		t.Fatal(err)
	}
	r4.State = RunCreating // as if the create's answer never arrived
	if err := s.persist(); err != nil {
		t.Fatal(err)
	}
	l.drive(lost.ID, nil)
	r4 = l.open().j.find(lost.ID)
	t.Logf("  created %s, reattached %s, completed %v", made.ID, r4.SessionID, r4.Completed())
	if r4.SessionID != made.ID || r4.CreateRetried || !r4.Completed() {
		t.Fatalf("lost create = %+v", r4)
	}
	if err := l.open().Done(r4); err != nil {
		t.Fatal(err)
	}

	t.Log("4. cancel: a run in a long bash command is interrupted and dropped")
	third := liveTask("")
	plan3 := l.plan(third, "Wait", "Use your bash tool to run exactly: sleep 300. Then reply finished.")
	s = l.open()
	if _, err := s.Start(third.ID, plan3); err != nil {
		t.Fatal(err)
	}
	l.drive(third.ID, func(m []Message) bool { return len(m) > 0 && m[len(m)-1].Type == "tool_use" })
	s = l.open()
	r3 := s.j.find(third.ID)
	if r3.State != RunSubmitted {
		t.Fatalf("cancel target = %+v", r3)
	}
	start = time.Now()
	if err := s.Cancel(ctx, r3); err != nil {
		t.Fatal(err)
	}
	var info sessionInfo
	if err := s.client.call(ctx, http.MethodGet, "/sessions/"+url.PathEscape(r3.SessionID), nil, &info); err != nil {
		t.Fatal(err)
	}
	cleanup, unresolved := s.Pending()
	t.Logf("  session %s status %s after %s; runs %d, cleanup %d, unresolved %d", r3.SessionID, info.Status, time.Since(start).Round(time.Millisecond), len(s.Runs()), cleanup, unresolved)
	if info.Status != "idle" || len(s.Runs()) != 0 || cleanup != 0 || unresolved != 0 {
		t.Fatal("cancel did not stop the session")
	}

	if os.Getenv("OMA_LIVE_RECORD") == "1" {
		l.record(s.client, r1.SessionID, r3.SessionID)
	}
}

func hasToolResult(messages []Message, text string) bool {
	for _, m := range messages {
		if m.Type == "tool_result" && strings.Contains(m.Output, text) {
			return true
		}
	}
	return false
}

// record writes the sessions' OMA responses as fixtures, after checking they
// carry no credential.
func (l *live) record(c *Client, twoTurns, cancelled string) {
	for name, path := range map[string]string{
		"session_get.json":      "/sessions/" + url.PathEscape(twoTurns),
		"events_two_turns.json": "/sessions/" + url.PathEscape(twoTurns) + "/events?limit=100&order=asc",
		"events_cancelled.json": "/sessions/" + url.PathEscape(cancelled) + "/events?limit=100&order=asc",
	} {
		var v any
		if err := c.call(context.Background(), http.MethodGet, path, nil, &v); err != nil {
			l.t.Fatal(err)
		}
		raw, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			l.t.Fatal(err)
		}
		for _, leak := range []string{l.conn.APITicket, "mat_", "sk-ant"} {
			if bytes.Contains(raw, []byte(leak)) {
				l.t.Fatalf("%s holds a credential; not recorded", name)
			}
		}
		if err := os.WriteFile(filepath.Join("testdata", name), append(raw, '\n'), 0o644); err != nil {
			l.t.Fatal(err)
		}
		l.t.Logf("recorded testdata/%s (%d bytes)", name, len(raw))
	}
}
