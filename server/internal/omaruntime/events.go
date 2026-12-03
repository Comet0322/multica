package omaruntime

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

type event struct {
	ID        string `json:"id"`
	ToolUseID string `json:"tool_use_id"`
	// ProcessedAt is null for a sent event still queued.
	ProcessedAt string `json:"processed_at"`
	Type        string `json:"type"`
	Name        string `json:"name"`
	Content     []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Input      map[string]any `json:"input"`
	StopReason struct {
		Type string `json:"type"`
	} `json:"stop_reason"`
	Error struct {
		Message     string `json:"message"`
		RetryStatus struct {
			Type string `json:"type"`
		} `json:"retry_status"`
	} `json:"error"`
}

func (e event) text() string {
	var parts []string
	for _, c := range e.Content {
		if c.Type == "text" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// Message is a run's event as Multica's task messages take it
// (POST /api/daemon/tasks/{id}/messages). IdempotencyKey makes a replay after
// a crash harmless.
type Message struct {
	Seq            int            `json:"seq"`
	Type           string         `json:"type"`
	Content        string         `json:"content,omitempty"`
	CallID         string         `json:"call_id,omitempty"`
	Tool           string         `json:"tool,omitempty"`
	Input          map[string]any `json:"input,omitempty"`
	Output         string         `json:"output,omitempty"`
	IdempotencyKey string         `json:"idempotency_key"`
}

// message maps an event to the Message it reports, if any.
func (e event) message() (Message, bool) {
	m := Message{IdempotencyKey: "oma:" + e.ID}
	switch e.Type {
	case "agent.message":
		m.Type, m.Content = "text", e.text()
	case "agent.tool_use", "agent.mcp_tool_use":
		m.Type, m.CallID, m.Tool, m.Input = "tool_use", e.ID, e.Name, e.Input
	case "agent.tool_result", "agent.mcp_tool_result":
		m.Type, m.CallID, m.Output = "tool_result", e.ToolUseID, e.text()
	case "session.error":
		m.Type, m.Content = "error", e.Error.Message
	default:
		return Message{}, false
	}
	return m, true
}

// interruptedMessage is the session.error OMA records when the turn's Work
// run failed because its host restarted or the harness exited.
const interruptedMessage = "Work run failed"

// ContinuationPrompt is the one message sent after an interrupted turn. The
// turn may have had effects, so the original prompt is never replayed.
const ContinuationPrompt = "The previous turn was interrupted before it finished. Check the workspace state and continue the task."

// apply moves the run by one of its own events and reports whether it ended it.
// A first interruption does not end it: the run waits to send its continuation.
func (r *Run) apply(e event) bool {
	switch e.Type {
	case "agent.message":
		r.Output = e.text()
	case "session.error":
		if e.Error.RetryStatus.Type != "retrying" {
			r.Failure = e.Error.Message
			r.Interrupted = e.Error.Message == interruptedMessage && e.Error.RetryStatus.Type == "exhausted"
		}
	case "session.status_idle":
		interrupted := r.Interrupted
		r.Interrupted = false
		if e.StopReason.Type == "retries_exhausted" && interrupted && !r.Resumed {
			r.Failure, r.Resumed, r.State = "", true, RunInterrupted
			return false
		}
		if e.StopReason.Type != "end_turn" && r.Failure == "" {
			r.Failure = "OMA stopped: " + e.StopReason.Type
			if e.StopReason.Type == "requires_action" {
				r.Failure += " (OMA waits on a tool call: either the OMA agent asks for confirmation, so set its permission policy to always_allow, or OMA restarted during the call)"
			}
		}
		return true
	case "session.status_terminated", "session.deleted":
		r.Failure = "OMA session terminated"
		return true
	}
	return false
}

// poll reads the run's new events, reports each before moving past it and
// finishes the run at its terminal event. Events are listed in ascending
// order. Without a page cursor it lists again from the last handled event's
// processed_at (created_at filters compare it, inclusively) and skips every
// event up to and including Cursor, because events can share a timestamp. A
// page cursor is sent with the filters of the request that returned it.
func (s *Sessions) poll(ctx context.Context, r *Run, report func(context.Context, Message) error) error {
	q := url.Values{"limit": {"100"}, "order": {"asc"}}
	skipping := r.Page == "" && r.Cursor != ""
	if r.Page != "" {
		q.Set("page", r.Page)
		if r.PageFrom != "" {
			q.Set("created_at[gte]", r.PageFrom)
		}
	} else if r.CursorAt != "" {
		q.Set("created_at[gte]", r.CursorAt)
	}
	var page struct {
		Data     []event `json:"data"`
		NextPage string  `json:"next_page"`
	}
	var fresh []event
	for {
		page.Data, page.NextPage = nil, ""
		if err := s.client.call(ctx, http.MethodGet, "/sessions/"+url.PathEscape(r.SessionID)+"/events?"+q.Encode(), nil, &page); err != nil {
			if notFound(err) {
				return s.finish(r, "OMA session no longer exists")
			}
			return err
		}
		fresh = page.Data
		if skipping {
			fresh = nil
			for i, e := range page.Data {
				if e.ID == r.Cursor {
					fresh, skipping = page.Data[i+1:], false
					break
				}
			}
		}
		if !skipping || page.NextPage == "" {
			break
		}
		if page.NextPage == q.Get("page") {
			return fmt.Errorf("OMA pagination cursor did not advance")
		}
		q.Set("page", page.NextPage)
	}
	if skipping {
		return fmt.Errorf("OMA event %s is missing from session %s history", r.Cursor, r.SessionID)
	}
	for _, e := range fresh {
		if e.ID == "" {
			return fmt.Errorf("OMA event has no ID")
		}
		if e.ID == r.Cursor {
			continue
		}
		// A new session's history is all this run's. A continued session's
		// run starts at the user message carrying its prompt.
		if !r.Started && e.Type == "user.message" && e.text() == r.Plan.Prompt {
			r.Started = true
			r.State = RunSubmitted
		}
		ended := false
		switch {
		case r.State == RunContinuing:
			// Events before the continuation message belong to the
			// interrupted turn, which was reported and decided already.
			if e.Type == "user.message" && e.text() == ContinuationPrompt {
				r.State = RunSubmitted
			}
		default:
			if !r.Started && e.Type == "user.message" && e.text() == r.Plan.Prompt {
				r.Started = true
				r.State = RunSubmitted
			}
			if r.Started {
				if m, ok := e.message(); ok {
					m.Seq = r.Seq + 1
					if err := report(ctx, m); err != nil {
						return err
					}
					r.Seq++
				}
				ended = r.apply(e)
			}
		}
		r.Cursor, r.CursorAt = e.ID, e.ProcessedAt
		r.Page, r.PageFrom = "", ""
		if ended {
			r.State = RunFinished
		}
		if err := s.persist(); err != nil {
			return err
		}
		if ended || r.State == RunInterrupted {
			return nil
		}
	}
	r.Page, r.PageFrom = "", ""
	if page.NextPage != "" {
		if page.NextPage == q.Get("page") {
			return fmt.Errorf("OMA pagination cursor did not advance")
		}
		r.Page, r.PageFrom = page.NextPage, q.Get("created_at[gte]")
	}
	if err := s.persist(); err != nil {
		return err
	}
	if r.State == RunSubmitting {
		return fmt.Errorf("submission not yet confirmed; inspect OMA session %s before any manual resubmission", r.SessionID)
	}
	if r.State == RunContinuing {
		return fmt.Errorf("continuation not yet confirmed; inspect OMA session %s before any manual resend", r.SessionID)
	}
	return nil
}
