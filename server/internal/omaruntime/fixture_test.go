package omaruntime

import (
	"encoding/json"
	"testing"
)

// recordedEvents returns a recorded event page, with the text of the n-th
// user.message replaced by prompts[n] so a run can find its start.
func recordedEvents(t *testing.T, name string, prompts ...string) []map[string]any {
	t.Helper()
	var events []map[string]any
	n := 0
	for _, raw := range fixture(t, name)["data"].([]any) {
		e := raw.(map[string]any)
		if e["type"] == "user.message" && n < len(prompts) {
			e["content"] = []map[string]string{{"type": "text", "text": prompts[n]}}
			n++
		}
		events = append(events, e)
	}
	return events
}

// recordedTurn counts the reported events of a turn and its last reply. Turn
// 0 is the session's first, whose prompt OMA does not list (initial_events).
func recordedTurn(events []map[string]any, turn int) (messages int, reply string) {
	seen := 0
	for _, e := range events {
		switch e["type"] {
		case "user.message":
			seen++
		case "agent.message":
			if seen == turn {
				messages++
				reply = e["content"].([]any)[0].(map[string]any)["text"].(string)
			}
		case "agent.tool_use", "agent.tool_result", "session.error":
			if seen == turn {
				messages++
			}
		}
	}
	return messages, reply
}

func (h *harness) setEvents(session string, events []map[string]any) {
	h.oma.mu.Lock()
	defer h.oma.mu.Unlock()
	h.oma.sessions[session].events = events
}

// The recorded issue run, then its follow-up on the same session: the
// follow-up reports only the events after its own prompt.
func TestRecordedIssueRunThenFollowUp(t *testing.T) {
	h := setup(t)
	r := h.start("task-1", "")
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	all := recordedEvents(t, "events_two_turns.json")
	firstMessages, firstReply := recordedTurn(all, 0)
	followMessages, followReply := recordedTurn(all, 1)
	end := 0
	for i, e := range all {
		if e["type"] == "session.status_idle" {
			end = i + 1
			break
		}
	}
	h.setEvents("sess_1", all[:end:end])
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if !r.Completed() || r.Output != firstReply || len(h.messages) != firstMessages {
		t.Fatalf("first run = %+v, messages = %d, want %d ending %q", r, len(h.messages), firstMessages, firstReply)
	}
	if err := h.s.Done(r); err != nil {
		t.Fatal(err)
	}

	h.messages = nil
	h.oma.mu.Lock()
	h.oma.sessions["sess_1"].statuses = []string{"idle"}
	h.oma.mu.Unlock()
	follow := h.start("task-2", "sess_1")
	h.setEvents("sess_1", recordedEvents(t, "events_two_turns.json", follow.Plan.Prompt))
	h.restart()
	follow = h.run("task-2")
	for range 3 {
		if err := h.advance(follow); err != nil {
			t.Fatal(err)
		}
	}
	if !follow.Completed() || !follow.Continued || follow.SessionID != "sess_1" || follow.Output != followReply || len(h.messages) != followMessages {
		t.Fatalf("follow-up = %+v, messages = %+v, want %d ending %q", follow, h.messages, followMessages, followReply)
	}
	if h.messages[0].Type != "tool_use" || h.messages[1].Type != "tool_result" || h.messages[1].CallID != h.messages[0].CallID {
		t.Fatalf("tool call not paired: %+v", h.messages)
	}
}

// OMA ends an interrupted turn idle with end_turn, after the tool's result.
func TestRecordedInterruptedTurn(t *testing.T) {
	h, r := startOnLog(t, 100)
	h.setEvents("sess_1", recordedEvents(t, "events_cancelled.json"))
	if err := h.advance(r); err != nil {
		t.Fatal(err)
	}
	if r.State != RunFinished || len(h.messages) < 2 || h.messages[0].Type != "tool_use" || h.messages[1].Type != "tool_result" {
		t.Fatalf("run = %+v, messages = %+v", r, h.messages)
	}
}

// The session read decides continuation: its agent comes back as an object.
func TestRecordedSessionReadsForContinuation(t *testing.T) {
	raw, _ := json.Marshal(fixture(t, "session_get.json"))
	var info sessionInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		t.Fatal(err)
	}
	if info.Status != "idle" || sessionAgentID(info.Agent) == "" || info.EnvironmentID == "" || len(info.Metadata[MetaFingerprint]) != 64 || info.Metadata[MetaTaskID] == "" {
		t.Fatalf("session = %+v", info)
	}
}
