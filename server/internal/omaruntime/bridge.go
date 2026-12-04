package omaruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Provider is the Multica runtime provider the bridge registers.
const Provider = "open_managed_agents"

// BridgeConfig is one workspace's bridge between Multica's daemon task
// protocol and its OMA connection.
type BridgeConfig struct {
	WorkspaceID string
	// DaemonID names the managed daemon. It must not depend on the
	// connection's settings, so the runtime keeps its ID when they change.
	DaemonID string
	Name     string
	// MulticaURL and MulticaTicket reach the Multica daemon API; the ticket
	// is the connection's daemon token.
	MulticaURL    string
	MulticaTicket string
	Conn          Connection
	// MulticaMCPURL is the Multica server's MCP endpoint as OMA reaches it
	// (<public URL>/api/mcp); empty attaches no Multica tools to the session.
	MulticaMCPURL string
	LoadJournal   func(context.Context) ([]byte, error)
	SaveJournal   func(context.Context, []byte) error
	// OnReady runs once the runtime is registered.
	OnReady      func(ctx context.Context, runtimeID string) error
	PollInterval time.Duration
	Sessions     Options
}

// Bridge claims the tasks of its runtime and runs each as an OMA session.
// One bridge per connection: the caller guarantees no other runs its journal.
type Bridge struct {
	cfg       BridgeConfig
	multica   *Client
	log       *slog.Logger
	sessions  *Sessions
	runtimeID string
	// pinned is the session each task last reported to Multica.
	pinned map[string]string
	turn   int
	// files is what the bridge holds for each task's uploads (attachments.go).
	files map[string]*taskFiles
	// tickets holds the task token of each leader and quick-create task until
	// its result is delivered. Never journaled: a restart loses it.
	tickets map[string]string
	// skills keeps OMA's copies of Multica's skills; made on first use.
	skills *SkillSync
	// root is the context Run was given. Attachment transfers take their own
	// budget from it, outside the step's deadline.
	root context.Context
	// pending holds the tasks whose planning hit an error that may pass. They
	// stay claimed in Multica; planning is retried on later steps. Not
	// journaled: a restart drops them, and Multica hands them out again once
	// their prepare lease lapses.
	pending []*pendingClaim
}

// pendingClaim is a claimed task whose planning is to be retried.
type pendingClaim struct {
	task *ClaimedTask
	// deadline ends the retries: the run's overall budget, counted from the claim.
	deadline time.Time
	attempts int
	retryAt  time.Time
	// leasedAt is when Multica was last told the task is still being prepared.
	leasedAt time.Time
}

var (
	// stepTimeout bounds one step's calls to Multica and OMA. A heartbeat
	// follows every step and the runtime goes stale after 150 s, so a step
	// must end well before.
	stepTimeout = 30 * time.Second
	// prepareLeaseEvery is how often a task kept for retry is reported as
	// still being prepared (Multica's lease lasts 45 s). Without it Multica
	// fails a dispatched task after five minutes.
	prepareLeaseEvery = 15 * time.Second
	// transferBudget is the time one task's attachments get to move, in or
	// out. It is fixed, not proportional to the size, because sizes are only
	// learned file by file, and it fits the 100 MB a task may carry in at
	// about 0.7 MB/s in each direction, download then upload. The step's
	// 30 s covered 25 MB only on a 7 Mbit/s link, and then the whole task
	// failed.
	transferBudget = 5 * time.Minute
	// A task whose planning keeps failing is retried after planRetryBase,
	// doubling up to planRetryMax.
	planRetryBase = 5 * time.Second
	planRetryMax  = time.Minute
)

func NewBridge(cfg BridgeConfig) (*Bridge, error) {
	if cfg.WorkspaceID == "" || cfg.DaemonID == "" {
		return nil, fmt.Errorf("workspace and daemon IDs are required")
	}
	if err := cfg.Conn.Validate(); err != nil {
		return nil, err
	}
	base, err := apiBase(cfg.MulticaURL)
	if err != nil {
		return nil, fmt.Errorf("Multica URL: %w", err)
	}
	if strings.TrimSpace(cfg.MulticaTicket) == "" {
		return nil, fmt.Errorf("Multica daemon credential is required")
	}
	if cfg.Name == "" {
		cfg.Name = "Open Managed Agents"
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = 3 * time.Second
	}
	if cfg.Sessions.Log == nil {
		cfg.Sessions.Log = slog.Default()
	}
	multica := newClient("Multica", base, cfg.MulticaTicket, cfg.WorkspaceID)
	// The brief names the merged platform skill, not the per-domain built-ins
	// the server would otherwise redirect a client that does not say so.
	multica.capabilities = "platform-skill-v1"
	return &Bridge{cfg: cfg, multica: multica, log: cfg.Sessions.Log, root: context.Background(), pinned: map[string]string{}, files: map[string]*taskFiles{}, tickets: map[string]string{}}, nil
}

// Run registers the runtime and runs until ctx ends or the bridge cannot
// continue: lost runtime access, a journal it cannot write, or an OMA key
// that no longer may stop sessions. It resumes its journal on start.
func (b *Bridge) Run(ctx context.Context) error {
	b.root = ctx
	s, err := Open(ctx, b.cfg.Conn, b.cfg.LoadJournal, b.cfg.SaveJournal, b.cfg.Sessions)
	if err != nil {
		return err
	}
	b.sessions = s
	// Check access before taking work. Runs already in the journal still
	// reconcile when the environment is gone.
	if cleanup, unresolved := s.Pending(); len(s.Runs()) == 0 && cleanup == 0 && unresolved == 0 {
		if err := s.Client().CheckEnvironment(ctx, b.cfg.Conn.EnvironmentID); err != nil {
			return err
		}
	}
	if err := b.register(ctx); err != nil {
		return err
	}
	b.log.InfoContext(ctx, "OMA runtime registered", "workspace_id", b.cfg.WorkspaceID, "runtime_id", b.runtimeID)
	if b.cfg.OnReady != nil {
		if err := b.cfg.OnReady(ctx, b.runtimeID); err != nil {
			return err
		}
	}
	ticker := time.NewTicker(b.cfg.PollInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := s.Cleanup(ctx); err != nil {
			if fatal(err) || errors.Is(err, ErrCleanupUnauthorized) {
				return err
			}
			b.log.WarnContext(ctx, "OMA session cleanup will retry", "error", err)
		}
		// The heartbeat runs even while steps fail, so the runtime stays online.
		if err := b.heartbeat(ctx); err != nil {
			var denied *APIError
			if errors.As(err, &denied) && (denied.Status == 401 || denied.Status == 403 || denied.Status == 404) {
				return fmt.Errorf("runtime access lost: %w", err)
			}
			b.log.WarnContext(ctx, "OMA runtime heartbeat failed", "error", err)
		} else if err := b.boundedStep(ctx); err != nil {
			if fatal(err) {
				return err
			}
			b.log.WarnContext(ctx, "OMA bridge step will retry", "error", err)
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	return nil
}

func fatal(err error) bool {
	var diskErr *PersistenceError
	return errors.As(err, &diskErr)
}

func (b *Bridge) register(ctx context.Context) error {
	var response struct {
		Runtimes []struct {
			ID       string `json:"id"`
			Provider string `json:"provider"`
		} `json:"runtimes"`
	}
	err := b.multica.call(ctx, http.MethodPost, "/api/daemon/register", map[string]any{
		"workspace_id": b.cfg.WorkspaceID, "daemon_id": b.cfg.DaemonID, "device_name": b.cfg.Name,
		"runtimes": []map[string]string{{"name": b.cfg.Name, "type": Provider, "status": "online", "runtime_mode": "cloud"}},
	}, &response)
	if err != nil {
		return fmt.Errorf("register runtime: %w", err)
	}
	if len(response.Runtimes) != 1 || response.Runtimes[0].ID == "" || response.Runtimes[0].Provider != Provider {
		return fmt.Errorf("invalid runtime registration response")
	}
	b.runtimeID = response.Runtimes[0].ID
	return nil
}

func (b *Bridge) heartbeat(ctx context.Context) error {
	return b.multica.call(ctx, http.MethodPost, "/api/daemon/heartbeat", map[string]any{"runtime_id": b.runtimeID}, nil)
}

func (b *Bridge) boundedStep(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	return b.step(ctx)
}

// transfer returns the context for moving a task's attachments. It outlives
// the step's deadline, ends with the budget or the bridge, and heartbeats
// while it lasts, since the loop that normally does is busy.
func (b *Bridge) transfer() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(b.root, transferBudget)
	go func() {
		tick := time.NewTicker(b.cfg.PollInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				_ = b.heartbeat(ctx)
			}
		}
	}()
	return ctx, cancel
}

// step advances every run, then claims work while capacity remains. A
// failing run does not stall the others; rotating the first run keeps a slow
// one from going first every time.
func (b *Bridge) step(ctx context.Context) error {
	var firstErr error
	keep := func(taskID string, err error) error {
		if fatal(err) {
			return err
		}
		if firstErr == nil {
			firstErr = fmt.Errorf("task %s: %w", taskID, err)
		}
		return nil
	}
	runs := b.sessions.Runs()
	for i := range runs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		r := runs[(b.turn+i)%len(runs)]
		if err := b.stepRun(ctx, r); err != nil {
			if err := keep(r.TaskID, err); err != nil {
				return err
			}
		}
	}
	b.turn++
	// admitted settles what a planning attempt came to. It reports whether
	// claiming should stop for this step.
	admitted := func(r *Run, err error) (stop bool, fatalErr error) {
		if err != nil {
			if fatal(err) {
				return true, err
			}
			if firstErr == nil {
				firstErr = err
			}
			return true, nil
		}
		if r == nil {
			return false, nil
		}
		if err := b.stepRun(ctx, r); err != nil {
			return false, keep(r.TaskID, err)
		}
		return false, nil
	}
	b.extendLeases(ctx)
	for _, p := range b.duePending() {
		if ctx.Err() != nil {
			break
		}
		r, err := b.admit(ctx, p)
		if _, err := admitted(r, err); err != nil {
			return err
		}
	}
	for len(b.sessions.Runs())+len(b.pending) < b.cfg.Conn.MaxConcurrency && ctx.Err() == nil {
		r, err := b.claim(ctx)
		stop, err := admitted(r, err)
		if err != nil {
			return err
		}
		// No run is a task kept for a retry or no task at all, and a failed
		// step means OMA or Multica is likely struggling: take no more work.
		if stop || r == nil {
			break
		}
	}
	return firstErr
}

func (b *Bridge) taskCall(ctx context.Context, taskID, suffix string, body any) error {
	return b.multica.call(ctx, http.MethodPost, "/api/daemon/tasks/"+url.PathEscape(taskID)+suffix, body, nil)
}

// claim takes the runtime's next task and admits it; nil when there is no
// task, or when planning it is kept for a retry.
func (b *Bridge) claim(ctx context.Context) (*Run, error) {
	var response struct {
		Task *ClaimedTask `json:"task"`
	}
	if err := b.multica.call(ctx, http.MethodPost, "/api/daemon/runtimes/"+url.PathEscape(b.runtimeID)+"/tasks/claim", map[string]any{}, &response); err != nil {
		return nil, fmt.Errorf("claim: %w", err)
	}
	t := response.Task
	if t == nil {
		return nil, nil
	}
	if t.ID == "" {
		return nil, fmt.Errorf("claimed task has no ID")
	}
	p := &pendingClaim{task: t, deadline: time.Now().Add(b.sessions.opts.RunTimeout), leasedAt: time.Now()}
	if i := slices.IndexFunc(b.pending, func(q *pendingClaim) bool { return q.task.ID == t.ID }); i >= 0 {
		// Multica handed a kept task out again, with a fresh credential.
		p = b.pending[i]
		p.task = t
	}
	return b.admit(ctx, p)
}

// admit plans a claimed task and records its run. A task the runtime cannot
// run, because of its settings or what OMA or Multica answers for it, is
// recorded as failed, so it is reported like any run. An error that may pass
// (transientPlanError) fails nothing: the task stays claimed and admit
// returns no run, to be called again once p.retryAt has passed, until the
// task's overall deadline.
func (b *Bridge) admit(ctx context.Context, p *pendingClaim) (*Run, error) {
	t := p.task
	plan, err := b.plan(ctx, t)
	if err != nil {
		if transientPlanError(err) && time.Now().Before(p.deadline) {
			p.attempts++
			p.retryAt = time.Now().Add(planRetryDelay(p.attempts, err))
			if !slices.Contains(b.pending, p) {
				b.pending = append(b.pending, p)
			}
			b.log.WarnContext(ctx, "OMA runtime will retry planning a task", "task_id", t.ID, "attempt", p.attempts, "error", err)
			return nil, nil
		}
		b.pending = slices.DeleteFunc(b.pending, func(q *pendingClaim) bool { return q == p })
		if transientPlanError(err) {
			err = fmt.Errorf("planning did not succeed before the run's deadline: %w", err)
		}
		b.log.WarnContext(ctx, "OMA runtime refused a task", "task_id", t.ID, "error", err)
		return b.sessions.Refuse(t.ID, err.Error())
	}
	b.pending = slices.DeleteFunc(b.pending, func(q *pendingClaim) bool { return q == p })
	b.holdTaskFiles(t)
	r, err := b.sessions.Start(t.ID, plan)
	if err == nil && plan.needsTicket() {
		b.tickets[t.ID] = t.AuthTicket
	}
	return r, err
}

// transientPlanError reports whether a planning error may pass by itself: an
// answer of 5xx, 429 or 408, no answer, or the end of a deadline. Anything
// else, a refused setting or an answer such as 401 or 404, would come out the
// same next time.
func transientPlanError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var transport *TransportError
	if errors.As(err, &transport) {
		return true
	}
	var api *APIError
	return errors.As(err, &api) && (api.Status >= 500 || api.Status == http.StatusTooManyRequests || api.Status == http.StatusRequestTimeout)
}

// planRetryDelay doubles from planRetryBase up to planRetryMax, or waits as
// long as the server asked.
func planRetryDelay(attempts int, err error) time.Duration {
	delay := planRetryBase
	for i := 1; i < attempts && delay < planRetryMax; i++ {
		delay *= 2
	}
	delay = min(delay, planRetryMax)
	var api *APIError
	if errors.As(err, &api) {
		delay = max(delay, api.RetryAfter)
	}
	return delay
}

// duePending lists the kept tasks whose retry time has come.
func (b *Bridge) duePending() []*pendingClaim {
	var due []*pendingClaim
	for _, p := range b.pending {
		if !time.Now().Before(p.retryAt) {
			due = append(due, p)
		}
	}
	return due
}

// extendLeases tells Multica the kept tasks are still being prepared. The
// answer does not matter: a lost lease costs a re-delivery, which planning
// handles like any claim.
func (b *Bridge) extendLeases(ctx context.Context) {
	for _, p := range b.pending {
		if time.Since(p.leasedAt) < prepareLeaseEvery {
			continue
		}
		p.leasedAt = time.Now()
		if err := b.multica.call(ctx, http.MethodPost, "/api/daemon/runtimes/"+url.PathEscape(b.runtimeID)+"/tasks/"+url.PathEscape(p.task.ID)+"/prepare-lease", map[string]any{}, nil); err != nil {
			b.log.WarnContext(ctx, "OMA runtime could not extend a task's prepare lease", "task_id", p.task.ID, "error", err)
		}
	}
}

func (b *Bridge) plan(ctx context.Context, t *ClaimedTask) (SessionPlan, error) {
	if t.RuntimeID != b.runtimeID || t.WorkspaceID != b.cfg.WorkspaceID {
		return SessionPlan{}, fmt.Errorf("claim identity does not match the bridge")
	}
	if t.Agent == nil {
		return SessionPlan{}, fmt.Errorf("associate an OMA agent in the Multica agent runtime configuration")
	}
	agent, err := ParseAgentConfig(t.Agent.RuntimeConfig)
	if err != nil {
		return SessionPlan{}, err
	}
	kind, err := t.Kind()
	if err != nil {
		return SessionPlan{}, err
	}
	tc := TaskContext{MulticaMCPURL: b.cfg.MulticaMCPURL}
	if kind == KindQuickCreate {
		if t.AuthTicket == "" {
			return SessionPlan{}, fmt.Errorf("claim is missing a task-scoped credential")
		}
		if _, err := BuildPlan(*t, b.cfg.Conn, agent, tc); err != nil {
			return SessionPlan{}, err
		}
		if err := b.prepareAgent(ctx, t, agent, &tc); err != nil {
			return SessionPlan{}, err
		}
		return BuildPlan(*t, b.cfg.Conn, agent, tc)
	}
	if t.AuthTicket == "" {
		return SessionPlan{}, fmt.Errorf("claim is missing a task-scoped credential")
	}
	asTask := newClient("Multica", b.multica.base, t.AuthTicket, b.cfg.WorkspaceID)
	var issueAttachments []multicaAttachment
	if t.IssueID != "" {
		var issue struct {
			Title       string              `json:"title"`
			Description string              `json:"description"`
			Attachments []multicaAttachment `json:"attachments"`
		}
		if err := asTask.call(ctx, http.MethodGet, "/api/issues/"+url.PathEscape(t.IssueID), nil, &issue); err != nil {
			return SessionPlan{}, fmt.Errorf("read issue: %w", err)
		}
		tc.IssueTitle, tc.IssueDescription = issue.Title, issue.Description
		issueAttachments = issue.Attachments
	}
	var taskContext struct {
		Requester *struct {
			ID string `json:"id"`
		} `json:"requester"`
	}
	if err := asTask.call(ctx, http.MethodGet, "/api/task-context", nil, &taskContext); err != nil {
		return SessionPlan{}, fmt.Errorf("read task context: %w", err)
	}
	if taskContext.Requester != nil {
		tc.RequesterID = taskContext.Requester.ID
	}
	// The first pass refuses what the runtime cannot run before anything is
	// created in OMA, and names the MCP URLs the vault must hold.
	plan, err := BuildPlan(*t, b.cfg.Conn, agent, tc)
	if err != nil {
		return SessionPlan{}, err
	}
	if err := b.prepareAgent(ctx, t, agent, &tc); err != nil {
		return SessionPlan{}, err
	}
	if len(plan.MCPServers) > 0 {
		if tc.VaultID, err = b.prepareVault(ctx, t, plan.MCPServers); err != nil {
			return SessionPlan{}, err
		}
	}
	transferCtx, endTransfer := b.transfer()
	attached, err := b.inbound(transferCtx, asTask, t, issueAttachments)
	endTransfer()
	if err != nil {
		return SessionPlan{}, err
	}
	tc.Attachments, tc.UnavailableAttachments = attached.Files, attached.Unavailable
	return BuildPlan(*t, b.cfg.Conn, agent, tc)
}

// prepareAgent puts what a session's agent override needs into tc: the
// Multica agent's skills uploaded to OMA (only changed ones are sent), and,
// when a skill or an effort needs them, the OMA agent's own skills and model,
// since the override replaces both.
func (b *Bridge) prepareAgent(ctx context.Context, t *ClaimedTask, agent AgentConfig, tc *TaskContext) error {
	var bundles []SkillBundle
	if kind, _ := t.Kind(); kind != KindQuickCreate {
		var err error
		if bundles, err = BuildSkillBundles(t.Agent.Skills); err != nil {
			return err
		}
	}
	if len(bundles) == 0 && (t.Agent.ThinkingLevel == "" || t.Agent.Model != "") {
		return nil
	}
	client := b.sessions.Client()
	detail, err := client.AgentDetail(ctx, agent.OMAAgentID)
	if err != nil {
		return err
	}
	tc.AgentModelID, tc.BaseSkills, tc.agentRead = detail.ModelID, detail.Skills, true
	if b.skills == nil {
		b.skills = newSkillSync(client)
	}
	for _, bundle := range bundles {
		ref, err := b.skills.Ensure(ctx, bundle)
		if err != nil {
			return fmt.Errorf("sync skill %q to OMA: %w", bundle.Slug, err)
		}
		tc.Skills = append(tc.Skills, ref)
	}
	return nil
}

// prepareVault returns the issue's vault holding the task's token as the
// bearer of every MCP server. The issue's earlier session names the vault, so
// a follow-up reuses it; the first run creates it. The bearer is replaced on
// every run, before anything is submitted, and OMA reads vaults live, so a
// continued session picks the new token up.
func (b *Bridge) prepareVault(ctx context.Context, t *ClaimedTask, servers []MCPServer) (string, error) {
	client := b.sessions.Client()
	name, metadata := vaultLabel(t)
	spec := VaultSpec{DisplayName: name, Metadata: metadata, Ticket: t.AuthTicket}
	for _, s := range servers {
		spec.URLs = append(spec.URLs, s.URL)
	}
	if t.PriorSessionID != "" {
		id, err := client.SessionVault(ctx, t.PriorSessionID)
		if err != nil {
			return "", err
		}
		spec.VaultID = id
	}
	id, err := client.PrepareVault(ctx, spec)
	if err != nil {
		return "", err
	}
	b.log.InfoContext(ctx, "OMA vault prepared", "task_id", t.ID, "vault_id", id, "reused", id == spec.VaultID)
	return id, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// stepRun follows the task's Multica status, advances its run and reports
// the outcome. A task Multica ended stops its session; nothing is reported.
func (b *Bridge) stepRun(ctx context.Context, r *Run) error {
	var status struct {
		Status string `json:"status"`
	}
	err := b.multica.call(ctx, http.MethodGet, "/api/daemon/tasks/"+url.PathEscape(r.TaskID)+"/status", nil, &status)
	if err != nil && !notFound(err) {
		return err
	}
	if err != nil || status.Status == "cancelled" || status.Status == "failed" || status.Status == "completed" {
		if err := b.sessions.Cancel(ctx, r); err != nil {
			return err
		}
		delete(b.pinned, r.TaskID)
		delete(b.files, r.TaskID)
		delete(b.tickets, r.TaskID)
		if status.Status == "cancelled" {
			return b.taskCall(ctx, r.TaskID, "/cancel-ack", map[string]any{})
		}
		return nil
	}
	if r.State == RunFinished {
		return b.deliver(ctx, r)
	}
	switch status.Status {
	case "dispatched":
		if err := b.taskCall(ctx, r.TaskID, "/start", map[string]any{}); err != nil {
			return err
		}
	case "running":
	default:
		return fmt.Errorf("unexpected Multica task status %q", status.Status)
	}
	report := func(ctx context.Context, m Message) error {
		return b.taskCall(ctx, r.TaskID, "/messages", map[string]any{"messages": []Message{m}})
	}
	if err := b.sessions.Advance(ctx, r, report); err != nil {
		return err
	}
	if r.SessionID != "" && b.pinned[r.TaskID] != r.SessionID {
		if err := b.taskCall(ctx, r.TaskID, "/session", map[string]string{"session_id": r.SessionID}); err != nil {
			return err
		}
		b.pinned[r.TaskID] = r.SessionID
	}
	if r.State == RunFinished {
		return b.deliver(ctx, r)
	}
	return nil
}

func (b *Bridge) deliver(ctx context.Context, r *Run) error {
	// A delivery that began stays this run's to finish, even after it failed
	// the run, so the evaluation of a blocked delegation is still recorded.
	if r.Completed() || r.Delivery != nil {
		if err := b.deliverTurn(ctx, r); err != nil {
			return err
		}
	}
	body := map[string]any{}
	if r.SessionID != "" {
		body["session_id"] = r.SessionID
	}
	suffix := "/complete"
	if r.Completed() {
		// The agent's files go to Multica before the task completes: the task
		// credential that uploads them ends with the task.
		transferCtx, endTransfer := b.transfer()
		notes, done, err := b.sendFiles(transferCtx, r)
		endTransfer()
		if err != nil {
			return err
		}
		if !done {
			return nil
		}
		body["output"] = withNotes(r.Output, notes)
	} else {
		suffix = "/fail"
		body["error"] = r.Failure
		body["failure_reason"] = "oma_execution"
	}
	if err := b.taskCall(ctx, r.TaskID, suffix, body); err != nil {
		return err
	}
	delete(b.pinned, r.TaskID)
	delete(b.files, r.TaskID)
	delete(b.tickets, r.TaskID)
	return b.sessions.Done(r)
}
