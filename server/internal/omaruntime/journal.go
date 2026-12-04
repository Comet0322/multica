package omaruntime

import (
	"encoding/json"
	"fmt"
	"time"
)

// RunState is where a run stands with OMA. A crash can stop a run in any
// state; the state says what is known and what must be checked on resume.
type RunState string

const (
	// RunPlanned: nothing was sent to OMA yet.
	RunPlanned RunState = "planned"
	// RunCreating: a session create was sent and its answer not recorded, so
	// a session may exist. It is looked up before any retry.
	RunCreating RunState = "creating"
	// RunSessionReady: the prior session is continued; the prompt is not sent.
	RunSessionReady RunState = "session_ready"
	// RunSubmitting: the prompt send was not confirmed. It is never resent;
	// the session's history settles whether it arrived.
	RunSubmitting RunState = "submitting"
	// RunSubmitted: OMA has the prompt; events are being read.
	RunSubmitted RunState = "submitted"
	// RunInterrupted: the turn ended because OMA's host restarted or the
	// harness exited (retries_exhausted after "Work run failed"). The one
	// continuation message is decided and not yet attempted.
	RunInterrupted RunState = "interrupted"
	// RunContinuing: the continuation send was not confirmed. It is never
	// resent; the session's history settles whether it arrived.
	RunContinuing RunState = "continuing"
	// RunFinished: the outcome is known and waits for the bridge to report it.
	RunFinished RunState = "finished"
)

// Journal is every active run of one connection plus the remote work still
// to stop. It is stored by the bridge (cloud_agent_connection.journal_encrypted)
// and holds no credential.
type Journal struct {
	// Cleanup lists sessions to interrupt; an entry stays until OMA confirms
	// the session stopped.
	Cleanup []CleanupEntry `json:"cleanup,omitempty"`
	// Unresolved lists creations whose lookup failed while their run was
	// being dropped. They stay until the lookup settles, outside Runs so they
	// take no execution capacity.
	Unresolved []UnresolvedCreate `json:"unresolved,omitempty"`
	Runs       []*Run             `json:"runs,omitempty"`
}

// CleanupEntry is one session to stop. After OMA accepts an interrupt the
// session needs seconds to finalize the interrupted turn, and another
// interrupt in that time makes OMA reject the finalization, so the entry
// records the acceptance and later ticks only read the session's status until
// the settle window passes (see settleWindow).
type CleanupEntry struct {
	SessionID string `json:"session_id"`
	// InterruptedAt is when OMA last accepted an interrupt; zero while none
	// was. A refused or unconfirmed send leaves it unchanged.
	InterruptedAt time.Time `json:"interrupted_at,omitzero"`
	// Interrupts counts the accepted interrupts; each doubles the next window.
	Interrupts int `json:"interrupts,omitempty"`
}

// UnmarshalJSON also reads the bare session ID that earlier journals held.
func (e *CleanupEntry) UnmarshalJSON(b []byte) error {
	var id string
	if json.Unmarshal(b, &id) == nil {
		*e = CleanupEntry{SessionID: id}
		return nil
	}
	type plain CleanupEntry
	return json.Unmarshal(b, (*plain)(e))
}

// UnresolvedCreate identifies a session OMA may have created for a task
// whose run already ended.
type UnresolvedCreate struct {
	TaskID          string    `json:"task_id"`
	AgentID         string    `json:"agent_id"`
	WorkspaceID     string    `json:"workspace_id"`
	CreateAttemptAt time.Time `json:"create_attempt_at"`
}

// Run is one task executing as an OMA session.
type Run struct {
	TaskID    string      `json:"task_id"`
	Plan      SessionPlan `json:"plan"`
	State     RunState    `json:"state"`
	SessionID string      `json:"session_id,omitempty"`
	// Continued means SessionID is Plan.PriorSession, whose history holds
	// earlier runs.
	Continued bool `json:"continued,omitempty"`
	// Interrupted means this turn's session.error said "Work run failed" with
	// its retries exhausted; the turn's idle event then decides.
	Interrupted bool `json:"interrupted,omitempty"`
	// Resumed means the run's one continuation was decided. A second
	// interruption fails the run.
	Resumed bool `json:"resumed,omitempty"`
	// Started means this run's prompt is in the session's history, so the
	// events read from here on belong to it.
	Started bool `json:"started,omitempty"`

	// Cursor is the last event handled; CursorAt its processed_at, empty when
	// it had none. Page is OMA's next page cursor and PageFrom the
	// created_at[gte] filter of the request that returned it.
	Cursor   string `json:"cursor,omitempty"`
	CursorAt string `json:"cursor_at,omitempty"`
	Page     string `json:"page,omitempty"`
	PageFrom string `json:"page_from,omitempty"`
	// Seq is the last Message.Seq reported.
	Seq int `json:"seq"`

	// Output is the last agent message; Failure is set when the run failed.
	Output  string `json:"output,omitempty"`
	Failure string `json:"failure,omitempty"`
	// Delivery is how far the bridge got with what it owes Multica after the
	// turn (the leader's delegation, the quick-created issue).
	Delivery *Delivery `json:"delivery,omitempty"`

	Deadline           time.Time `json:"deadline"`
	SubmissionDeadline time.Time `json:"submission_deadline,omitempty"`
	RetryAt            time.Time `json:"retry_at,omitempty"`
	// CreateAttemptAt is when the first create was sent. After an
	// unconfirmed create, sessions listed since then are matched by task ID
	// before the one retry CreateRetried allows.
	CreateAttemptAt time.Time `json:"create_attempt_at,omitempty"`
	CreateRetried   bool      `json:"create_retried,omitempty"`
}

// Completed reports a finished run that succeeded.
func (r *Run) Completed() bool { return r.State == RunFinished && r.Failure == "" }

// DecodeJournal parses a stored journal; empty input is an empty journal.
func DecodeJournal(b []byte) (*Journal, error) {
	var j Journal
	if len(b) == 0 {
		return &j, nil
	}
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("invalid OMA runtime journal: %w", err)
	}
	seen := map[string]bool{}
	for _, r := range j.Runs {
		if r == nil || r.TaskID == "" {
			return nil, fmt.Errorf("OMA runtime journal has a run without a task ID")
		}
		if seen[r.TaskID] {
			return nil, fmt.Errorf("OMA runtime journal has a duplicate task")
		}
		seen[r.TaskID] = true
		switch r.State {
		case RunPlanned, RunCreating, RunFinished:
		case RunSessionReady, RunSubmitting, RunSubmitted, RunInterrupted, RunContinuing:
			if r.SessionID == "" {
				return nil, fmt.Errorf("OMA runtime journal has a run without a session ID")
			}
		default:
			return nil, fmt.Errorf("OMA runtime journal has an unknown run state %q", r.State)
		}
	}
	for _, c := range j.Cleanup {
		if c.SessionID == "" {
			return nil, fmt.Errorf("OMA runtime journal has a cleanup entry without a session ID")
		}
	}
	return &j, nil
}

func (j *Journal) find(taskID string) *Run {
	for _, r := range j.Runs {
		if r.TaskID == taskID {
			return r
		}
	}
	return nil
}

func (j *Journal) remove(r *Run) {
	for i, existing := range j.Runs {
		if existing.TaskID == r.TaskID {
			j.Runs = append(j.Runs[:i], j.Runs[i+1:]...)
			return
		}
	}
}

func (j *Journal) queueCleanup(sessionID string) {
	for _, existing := range j.Cleanup {
		if existing.SessionID == sessionID {
			return
		}
	}
	j.Cleanup = append(j.Cleanup, CleanupEntry{SessionID: sessionID})
}

func (j *Journal) queueUnresolved(u UnresolvedCreate) {
	for _, existing := range j.Unresolved {
		if existing.TaskID == u.TaskID {
			return
		}
	}
	j.Unresolved = append(j.Unresolved, u)
}
