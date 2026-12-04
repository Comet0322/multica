package omaruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// ErrCleanupUnauthorized keeps cleanup pending until OMA access is restored.
var ErrCleanupUnauthorized = errors.New("OMA denied session cleanup; restore access or update the API key")

// Options tunes Sessions; zero values take the defaults.
type Options struct {
	// RunTimeout bounds a run from Start to its end (default 1 hour).
	RunTimeout time.Duration
	// SubmissionTimeout bounds how long an unconfirmed prompt may stay
	// unseen in the session's history (default 2 minutes).
	SubmissionTimeout time.Duration
	Log               *slog.Logger
}

// Sessions drives one connection's runs through OMA and keeps their journal.
// It is not safe for concurrent use: one bridge loop owns it.
type Sessions struct {
	client *Client
	conn   Connection
	j      *Journal
	save   func(context.Context, []byte) error
	opts   Options
}

// Open loads the journal and resumes its runs. load and save read and write
// the journal where the bridge keeps it.
func Open(ctx context.Context, conn Connection, load func(context.Context) ([]byte, error), save func(context.Context, []byte) error, opts Options) (*Sessions, error) {
	if err := conn.Validate(); err != nil {
		return nil, err
	}
	if load == nil || save == nil {
		return nil, fmt.Errorf("journal load and save are required")
	}
	client, err := NewClient(conn.BaseURL, conn.APITicket)
	if err != nil {
		return nil, err
	}
	raw, err := load(ctx)
	if err != nil {
		return nil, fmt.Errorf("load OMA runtime journal: %w", err)
	}
	j, err := DecodeJournal(raw)
	if err != nil {
		return nil, err
	}
	if opts.RunTimeout == 0 {
		opts.RunTimeout = time.Hour
	}
	if opts.SubmissionTimeout == 0 {
		opts.SubmissionTimeout = 2 * time.Minute
	}
	if opts.RunTimeout < time.Second || opts.SubmissionTimeout < time.Second {
		return nil, fmt.Errorf("timeouts must be at least one second")
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	return &Sessions{client: client, conn: conn, j: j, save: save, opts: opts}, nil
}

// Client is the connection's OMA client.
func (s *Sessions) Client() *Client { return s.client }

// Runs lists the active runs, finished ones still unreported included.
func (s *Sessions) Runs() []*Run { return append([]*Run(nil), s.j.Runs...) }

// Pending reports remote work still to stop.
func (s *Sessions) Pending() (cleanup, unresolved int) {
	return len(s.j.Cleanup), len(s.j.Unresolved)
}

// PersistenceError is a failed journal write; the bridge must stop rather
// than run on with state it cannot keep.
type PersistenceError struct{ Err error }

func (e *PersistenceError) Error() string { return "persist OMA runtime journal: " + e.Err.Error() }
func (e *PersistenceError) Unwrap() error { return e.Err }

func (s *Sessions) persist() error {
	raw, err := json.Marshal(s.j)
	if err != nil {
		return &PersistenceError{err}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.save(ctx, raw); err != nil {
		return &PersistenceError{err}
	}
	return nil
}

// Start records a planned run for a task. Starting a task that already has a
// run returns that run unchanged.
func (s *Sessions) Start(taskID string, plan SessionPlan) (*Run, error) {
	if r := s.j.find(taskID); r != nil {
		return r, nil
	}
	if taskID == "" || plan.Metadata[MetaTaskID] != taskID {
		return nil, fmt.Errorf("session plan does not belong to task %q", taskID)
	}
	r := &Run{TaskID: taskID, Plan: plan, State: RunPlanned, Deadline: time.Now().Add(s.opts.RunTimeout)}
	s.j.Runs = append(s.j.Runs, r)
	return r, s.persist()
}

// Refuse records a task the runtime cannot run as a finished, failed run, so
// it is reported like any other. Refusing a task that already has a run
// returns that run unchanged.
func (s *Sessions) Refuse(taskID, failure string) (*Run, error) {
	if r := s.j.find(taskID); r != nil {
		return r, nil
	}
	r := &Run{TaskID: taskID, State: RunFinished, Failure: failure, Plan: SessionPlan{Metadata: map[string]string{MetaTaskID: taskID}}}
	s.j.Runs = append(s.j.Runs, r)
	return r, s.persist()
}

// Advance moves a run as far as OMA allows now: continue or create its
// session, submit its prompt, then report its new events until it finishes.
// An error leaves the run to be advanced again later.
func (s *Sessions) Advance(ctx context.Context, r *Run, report func(context.Context, Message) error) error {
	if r.State == RunFinished {
		return nil
	}
	now := time.Now()
	if now.After(r.Deadline) || (!r.SubmissionDeadline.IsZero() && (!r.Started || r.State == RunContinuing) && now.After(r.SubmissionDeadline)) {
		if err := s.stopRemote(ctx, r); err != nil {
			return err
		}
		return s.finish(r, "OMA execution deadline exceeded")
	}
	if now.Before(r.RetryAt) {
		return nil
	}
	if r.State == RunCreating {
		if err := s.reattach(ctx, r); err != nil || r.State == RunFinished {
			return err
		}
	}
	if r.State == RunInterrupted {
		if err := s.resume(ctx, r); err != nil || r.State != RunSubmitted {
			return err
		}
	}
	if r.State == RunPlanned && r.Plan.PriorSession != "" {
		continued, err := s.continuable(ctx, r)
		if err != nil {
			return err
		}
		if continued {
			r.SessionID, r.Continued, r.State = r.Plan.PriorSession, true, RunSessionReady
			if err := s.persist(); err != nil {
				return err
			}
		}
	}
	if r.State == RunPlanned {
		if err := s.create(ctx, r); err != nil || r.State != RunSubmitted {
			return err
		}
	}
	if r.State == RunSessionReady {
		if err := s.submit(ctx, r); err != nil || r.State != RunSubmitted {
			return err
		}
	}
	if err := s.poll(ctx, r, report); err != nil || r.State != RunInterrupted {
		return err
	}
	return s.resume(ctx, r)
}

// Cancel stops a run's remote session and drops the run. A session that does
// not stop now stays queued for Cleanup.
func (s *Sessions) Cancel(ctx context.Context, r *Run) error {
	if r.State != RunFinished {
		if err := s.stopRemote(ctx, r); err != nil {
			return err
		}
	}
	return s.Done(r)
}

// Done drops a run once the bridge has reported it.
func (s *Sessions) Done(r *Run) error {
	s.j.remove(r)
	return s.persist()
}

func (s *Sessions) finish(r *Run, failure string) error {
	r.State, r.Failure = RunFinished, failure
	return s.persist()
}

// createRequest is the session create body. The prompt goes in as the initial
// event, so creating and submitting are one request.
func (s *Sessions) createRequest(r *Run) map[string]any {
	agent := agentSelector(r.Plan)
	resources := make([]map[string]string, 0, len(r.Plan.Attachments))
	for _, a := range r.Plan.Attachments {
		resources = append(resources, map[string]string{"type": "file", "file_id": a.FileID, "mount_path": a.MountPath})
	}
	request := map[string]any{
		"agent":          agent,
		"environment_id": s.conn.EnvironmentID,
		"title":          "Multica run " + r.TaskID,
		"metadata":       r.Plan.Metadata,
		"resources":      resources,
		"initial_events": userMessage(r.Plan.Prompt),
	}
	if r.Plan.VaultID != "" {
		request["vault_ids"] = []string{r.Plan.VaultID}
	}
	return request
}

// agentSelector is the session's agent: the bare ID, or an override of what
// the plan sets. A session's skills replace the agent's, so the agent's own
// come first.
func agentSelector(p SessionPlan) any {
	override := map[string]any{"type": "agent_with_overrides", "id": p.Agent}
	if len(p.MCPServers) > 0 {
		override["mcp_servers"] = mcpServerBodies(p.MCPServers)
	}
	if len(p.Skills) > 0 {
		override["skills"] = append(slices.Clone(p.BaseSkills), p.Skills...)
	}
	if p.Model != nil {
		model := map[string]any{"id": p.Model.ID}
		if p.Model.Effort != "" {
			model["effort"] = p.Model.Effort
		}
		override["model"] = model
	}
	if len(override) == 2 {
		return p.Agent
	}
	return override
}

func userMessage(prompt string) []map[string]any {
	return []map[string]any{{"type": "user.message", "content": []map[string]string{{"type": "text", "text": prompt}}}}
}

// create sends the session create and moves the run to RunSubmitted. Its
// intent is persisted first, so a lost answer is looked up, never blindly
// repeated. A rate-limited create waits; a refused one finishes the run.
func (s *Sessions) create(ctx context.Context, r *Run) error {
	r.State = RunCreating
	if r.CreateAttemptAt.IsZero() {
		r.CreateAttemptAt = time.Now()
	}
	if err := s.persist(); err != nil {
		return err
	}
	var session struct {
		ID string `json:"id"`
	}
	if err := s.client.call(ctx, http.MethodPost, "/sessions", s.createRequest(r), &session); err != nil {
		if rateLimited(err) {
			r.State, r.RetryAt = RunPlanned, time.Now().Add(retryDelay(err))
			return s.persist()
		}
		if definitelyRejected(err) {
			return s.finish(r, "OMA rejected session creation: "+err.Error())
		}
		return err
	}
	if session.ID == "" {
		return fmt.Errorf("OMA create returned no session ID")
	}
	r.SessionID, r.State, r.Started = session.ID, RunSubmitted, true
	return s.persist()
}

// reattach settles an unconfirmed create: the session it made, if listed,
// becomes the run's; otherwise the create is retried once.
func (s *Sessions) reattach(ctx context.Context, r *Run) error {
	sessionID, err := s.findCreated(ctx, r.Plan.Agent, r.TaskID, r.Plan.Metadata[MetaWorkspaceID], r.CreateAttemptAt)
	if err != nil {
		if definitelyRejected(err) {
			s.logPossibleSession(ctx, r.TaskID, r.Plan.Agent, err)
			return s.finish(r, "OMA rejected the session lookup after an unconfirmed create: "+err.Error())
		}
		r.RetryAt = time.Now().Add(retryDelay(err))
		if perr := s.persist(); perr != nil {
			return perr
		}
		return err
	}
	switch {
	case sessionID != "":
		r.SessionID, r.State, r.Started = sessionID, RunSubmitted, true
	case r.CreateRetried:
		return s.finish(r, "OMA session creation was not confirmed; inspect OMA sessions before retrying")
	default:
		r.CreateRetried, r.State = true, RunPlanned
	}
	return s.persist()
}

// createClockSkew widens the created_at lower bound of the lookup, because
// the attempt time comes from this host's clock and created_at from OMA's.
// The task ID identifies the session, so a wide window costs only a longer listing.
const createClockSkew = 5 * time.Minute

// maxCreateLookupPages bounds the lookup; one agent's sessions created within
// minutes of the attempt fit in far fewer pages.
const maxCreateLookupPages = 10

// findCreated returns the session an unconfirmed create made for a task, or
// "" when the agent has none carrying the task's ID since the attempt.
func (s *Sessions) findCreated(ctx context.Context, agentID, taskID, workspaceID string, attemptAt time.Time) (string, error) {
	q := url.Values{
		"agent_id":        {agentID},
		"created_at[gte]": {attemptAt.Add(-createClockSkew).UTC().Format(time.RFC3339)},
		"order":           {"desc"},
		"limit":           {"100"},
	}
	for range maxCreateLookupPages {
		var page struct {
			Data []struct {
				ID       string            `json:"id"`
				Metadata map[string]string `json:"metadata"`
			} `json:"data"`
			NextPage *string `json:"next_page"`
		}
		if err := s.client.call(ctx, http.MethodGet, "/sessions?"+q.Encode(), nil, &page); err != nil {
			return "", err
		}
		for _, session := range page.Data {
			if session.ID != "" && session.Metadata[MetaTaskID] == taskID && session.Metadata[MetaWorkspaceID] == workspaceID {
				return session.ID, nil
			}
		}
		if page.NextPage == nil || *page.NextPage == "" || *page.NextPage == q.Get("page") {
			return "", nil
		}
		q.Set("page", *page.NextPage)
	}
	// A truncated listing counts as not found, so the one retry or the
	// unconfirmed-creation failure applies instead of looking up forever.
	s.opts.Log.WarnContext(ctx, "OMA session lookup reached its page limit; treating the unconfirmed create as not found", "task_id", taskID, "agent_id", agentID, "pages", maxCreateLookupPages)
	return "", nil
}

type sessionInfo struct {
	Status        string            `json:"status"`
	Agent         json.RawMessage   `json:"agent"`
	EnvironmentID string            `json:"environment_id"`
	Metadata      map[string]string `json:"metadata"`
	VaultIDs      []string          `json:"vault_ids"`
}

// mcpServerBodies is the wire form of URL MCP servers: a session's agent
// override at create, and its agent update on a continued session.
func mcpServerBodies(servers []MCPServer) []map[string]string {
	bodies := make([]map[string]string, 0, len(servers))
	for _, m := range servers {
		bodies = append(bodies, map[string]string{"type": "url", "name": m.Name, "url": m.URL})
	}
	return bodies
}

// sessionMCPServers reads the URL MCP servers a session's agent carries.
func sessionMCPServers(raw json.RawMessage) []MCPServer {
	var agent struct {
		MCPServers []struct {
			Type string `json:"type"`
			Name string `json:"name"`
			URL  string `json:"url"`
		} `json:"mcp_servers"`
	}
	_ = json.Unmarshal(raw, &agent)
	servers := []MCPServer{}
	for _, m := range agent.MCPServers {
		if m.Type == "url" {
			servers = append(servers, MCPServer{Name: m.Name, URL: m.URL})
		}
	}
	return servers
}

func sameMCPServers(a, b []MCPServer) bool {
	if len(a) != len(b) {
		return false
	}
	a, b = slices.Clone(a), slices.Clone(b)
	order := func(x, y MCPServer) int { return strings.Compare(x.Name+"\x00"+x.URL, y.Name+"\x00"+y.URL) }
	slices.SortFunc(a, order)
	slices.SortFunc(b, order)
	return slices.Equal(a, b)
}

// continuable reports whether the prior session can take the follow-up: it
// is idle, no other run uses it, and it was created with the same agent,
// environment and fingerprint. Anything else starts a new session. Its MCP
// servers and task metadata are brought up to the plan's first, which OMA
// allows on an idle session; the comparison makes that harmless to repeat
// after a crash.
func (s *Sessions) continuable(ctx context.Context, r *Run) (bool, error) {
	for _, other := range s.j.Runs {
		if other != r && other.SessionID == r.Plan.PriorSession {
			return false, nil
		}
	}
	var info sessionInfo
	if err := s.client.call(ctx, http.MethodGet, "/sessions/"+url.PathEscape(r.Plan.PriorSession), nil, &info); err != nil {
		if definitelyRejected(err) {
			return false, nil
		}
		return false, err
	}
	if info.Status != "idle" || sessionAgentID(info.Agent) != r.Plan.Agent || info.EnvironmentID != s.conn.EnvironmentID {
		return false, nil
	}
	if info.Metadata[MetaFingerprint] != r.Plan.Fingerprint {
		return false, nil
	}
	if err := s.attachToSession(ctx, r.Plan.PriorSession, r.Plan.Attachments); err != nil {
		if definitelyRejected(err) {
			return false, nil
		}
		return false, err
	}
	update := map[string]any{}
	if !sameMCPServers(sessionMCPServers(info.Agent), r.Plan.MCPServers) {
		update["agent"] = map[string]any{"mcp_servers": mcpServerBodies(r.Plan.MCPServers)}
	}
	if patch := metadataPatch(info.Metadata, r.Plan.Metadata); len(patch) > 0 {
		update["metadata"] = patch
	}
	if len(update) == 0 {
		return true, nil
	}
	if err := s.client.call(ctx, http.MethodPost, "/sessions/"+url.PathEscape(r.Plan.PriorSession), update, nil); err != nil {
		if definitelyRejected(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// metadataPatch is what turns a session's multica_* metadata into the plan's.
// The session keeps the task ID it was created for, and OMA's inference proxy
// and the git gateway resolve the requester and task from it, so a follow-up
// must set its own. The fingerprint stays: it names how the session was made.
func metadataPatch(current, want map[string]string) map[string]any {
	patch := map[string]any{}
	for k, v := range want {
		if k != MetaFingerprint && current[k] != v {
			patch[k] = v
		}
	}
	for k := range current {
		if _, ok := want[k]; !ok && strings.HasPrefix(k, "multica_") && k != MetaFingerprint {
			patch[k] = nil
		}
	}
	return patch
}

// sessionAgentID reads the agent as a bare ID or as an object with an id.
func sessionAgentID(raw json.RawMessage) string {
	var id string
	if json.Unmarshal(raw, &id) == nil {
		return id
	}
	var obj struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &obj)
	return obj.ID
}

// submit sends the prompt to a continued session. The intent is persisted
// first; after an unconfirmed send the prompt is never resent.
func (s *Sessions) submit(ctx context.Context, r *Run) error {
	r.State = RunSubmitting
	r.SubmissionDeadline = time.Now().Add(s.opts.SubmissionTimeout)
	if err := s.persist(); err != nil {
		return err
	}
	err := s.client.call(ctx, http.MethodPost, "/sessions/"+url.PathEscape(r.SessionID)+"/events", map[string]any{"events": userMessage(r.Plan.Prompt)}, nil)
	switch {
	case err == nil:
		r.State = RunSubmitted
	case rateLimited(err):
		r.State, r.SubmissionDeadline, r.RetryAt = RunSessionReady, time.Time{}, time.Now().Add(retryDelay(err))
	case definitelyRejected(err) && r.Continued:
		// The prior session no longer takes messages. A definite refusal
		// delivered nothing, so a new session starts.
		r.SessionID, r.Continued, r.State, r.SubmissionDeadline = "", false, RunPlanned, time.Time{}
		r.Plan.PriorSession = ""
	case definitelyRejected(err):
		return s.finish(r, "OMA rejected the task message: "+err.Error())
	default:
		return err
	}
	return s.persist()
}

// resume sends the run's one continuation message after an interrupted turn,
// in the same session. The intent is persisted first; after an unconfirmed
// send the message is never resent, so a crash cannot send two.
func (s *Sessions) resume(ctx context.Context, r *Run) error {
	r.State = RunContinuing
	r.SubmissionDeadline = time.Now().Add(s.opts.SubmissionTimeout)
	if err := s.persist(); err != nil {
		return err
	}
	err := s.client.call(ctx, http.MethodPost, "/sessions/"+url.PathEscape(r.SessionID)+"/events", map[string]any{"events": userMessage(ContinuationPrompt)}, nil)
	switch {
	case err == nil:
		r.State = RunSubmitted
	case rateLimited(err):
		r.State, r.SubmissionDeadline, r.RetryAt = RunInterrupted, time.Time{}, time.Now().Add(retryDelay(err))
	case definitelyRejected(err):
		return s.finish(r, "OMA rejected the continuation after an interrupted turn: "+err.Error())
	default:
		return err
	}
	return s.persist()
}

// stopRemote queues the run's session for an interrupt. Without a session ID
// an unconfirmed create may still have made one, so it is looked up first; a
// failed lookup is kept as unresolved and retried by Cleanup, never blocking
// the run's end.
func (s *Sessions) stopRemote(ctx context.Context, r *Run) error {
	sessionID := r.SessionID
	if sessionID == "" && !r.CreateAttemptAt.IsZero() {
		found, err := s.findCreated(ctx, r.Plan.Agent, r.TaskID, r.Plan.Metadata[MetaWorkspaceID], r.CreateAttemptAt)
		if err != nil {
			s.logPossibleSession(ctx, r.TaskID, r.Plan.Agent, err)
			s.j.queueUnresolved(UnresolvedCreate{TaskID: r.TaskID, AgentID: r.Plan.Agent, WorkspaceID: r.Plan.Metadata[MetaWorkspaceID], CreateAttemptAt: r.CreateAttemptAt})
			return s.persist()
		}
		sessionID = found
	}
	if sessionID == "" {
		return nil
	}
	s.j.queueCleanup(sessionID)
	if err := s.persist(); err != nil {
		return err
	}
	if err := s.Cleanup(ctx); err != nil {
		var diskErr *PersistenceError
		if errors.As(err, &diskErr) {
			return err
		}
		s.opts.Log.WarnContext(ctx, "OMA session cleanup will retry", "session_id", sessionID, "error", err)
	}
	return nil
}

func (s *Sessions) logPossibleSession(ctx context.Context, taskID, agentID string, err error) {
	s.opts.Log.WarnContext(ctx, "OMA session lookup failed; a session may exist for this task and must be inspected", "task_id", taskID, "agent_id", agentID, "error", err)
}

// Cleanup retries the lookups of unresolved creations, then interrupts every
// queued session. An entry leaves its queue only once settled; a failing
// entry does not hold back the ones after it. Errors wrap
// ErrCleanupUnauthorized when OMA refused the key.
func (s *Sessions) Cleanup(ctx context.Context) error {
	if len(s.j.Unresolved) == 0 && len(s.j.Cleanup) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var errs error
	var unresolved []UnresolvedCreate
	for _, u := range s.j.Unresolved {
		if ctx.Err() != nil {
			unresolved = append(unresolved, u)
			continue
		}
		found, err := s.findCreated(ctx, u.AgentID, u.TaskID, u.WorkspaceID, u.CreateAttemptAt)
		switch {
		case err != nil:
			unresolved = append(unresolved, u)
			errs = errors.Join(errs, cleanupError(err))
		case found != "":
			s.j.queueCleanup(found)
		}
	}
	s.j.Unresolved = unresolved
	var cleanup []CleanupEntry
	for _, e := range s.j.Cleanup {
		if ctx.Err() != nil {
			cleanup = append(cleanup, e)
			continue
		}
		stopped, err := s.settle(ctx, &e)
		if !stopped {
			cleanup = append(cleanup, e)
		}
		if err != nil {
			errs = errors.Join(errs, cleanupError(err))
		}
	}
	s.j.Cleanup = cleanup
	if err := s.persist(); err != nil {
		return errors.Join(errs, err)
	}
	return errs
}

// settle moves one queued session toward stopped. While an accepted interrupt
// is settling it only reads the session's status; once the window passes with
// the session still running, it sends one more interrupt. Waiting on a
// session that is still running is not an error.
func (s *Sessions) settle(ctx context.Context, e *CleanupEntry) (stopped bool, err error) {
	if !e.InterruptedAt.IsZero() && time.Since(e.InterruptedAt) < settleWindow(e.Interrupts) {
		return s.client.sessionStopped(ctx, sessionPath(e.SessionID))
	}
	accepted, err := s.client.CancelSession(ctx, e.SessionID)
	if accepted {
		e.InterruptedAt, e.Interrupts = time.Now(), e.Interrupts+1
	}
	if errors.Is(err, errStillRunning) && accepted {
		return false, nil
	}
	return err == nil, err
}

func cleanupError(err error) error {
	var ae *APIError
	if errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden) {
		return fmt.Errorf("%w: %w", ErrCleanupUnauthorized, err)
	}
	return err
}

// OMA has no cancel endpoint: an interrupt stops the current turn and the
// session becomes idle. Sessions are never archived or deleted, so their
// history stays readable.
var (
	cancelConfirmWait = 3 * time.Second
	cancelConfirmPoll = 250 * time.Millisecond
	// cancelSettleWindow is how long a session may stay running after OMA
	// accepted an interrupt before another is sent. OMA needs about 3 s after
	// the process dies to finalize the interrupted turn (measured on kind:
	// idle after about 8 s), and an interrupt in that time makes it reject
	// the finalization, so the session never turns idle.
	cancelSettleWindow = 60 * time.Second
)

// maxSettleDoublings caps the backoff at 8 times cancelSettleWindow.
const maxSettleDoublings = 3

// settleWindow is how long to leave a session alone after its nth accepted
// interrupt; every further one doubles it.
func settleWindow(interrupts int) time.Duration {
	return cancelSettleWindow << min(max(interrupts-1, 0), maxSettleDoublings)
}

var errStillRunning = errors.New("waiting for OMA cancellation")

func sessionPath(sessionID string) string { return "/sessions/" + url.PathEscape(sessionID) }

// CancelSession interrupts a session and waits until it reads as stopped,
// reporting whether OMA accepted an interrupt. A session still running when
// the wait ends returns errStillRunning: it is settling, and the caller must
// not interrupt it again at once. A missing session counts as stopped. A
// stopped session is not sent an interrupt, and a refused interrupt counts
// once the session reads as stopped.
func (c *Client) CancelSession(ctx context.Context, sessionID string) (accepted bool, err error) {
	path := sessionPath(sessionID)
	if stopped, err := c.sessionStopped(ctx, path); err != nil || stopped {
		return false, err
	}
	interrupt := map[string]any{"events": []map[string]string{{"type": "user.interrupt"}}}
	if err := c.call(ctx, http.MethodPost, path+"/events", interrupt, nil); err != nil {
		if notFound(err) {
			return false, nil
		}
		if !definitelyRejected(err) {
			return false, err
		}
		if stopped, checkErr := c.sessionStopped(ctx, path); checkErr == nil && stopped {
			return false, nil
		}
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, cancelConfirmWait)
	defer cancel()
	for {
		stopped, err := c.sessionStopped(ctx, path)
		if err != nil {
			if ctx.Err() != nil {
				return true, errStillRunning
			}
			return true, err
		}
		if stopped {
			return true, nil
		}
		select {
		case <-ctx.Done():
			return true, errStillRunning
		case <-time.After(cancelConfirmPoll):
		}
	}
}

// sessionStopped reports whether the session is idle or terminated; a missing
// session counts as stopped.
func (c *Client) sessionStopped(ctx context.Context, path string) (bool, error) {
	var info sessionInfo
	if err := c.call(ctx, http.MethodGet, path, nil, &info); err != nil {
		if notFound(err) {
			return true, nil
		}
		return false, err
	}
	return info.Status == "idle" || info.Status == "terminated", nil
}
