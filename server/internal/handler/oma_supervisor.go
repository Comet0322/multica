package handler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/omaruntime"
)

// supervisorLease elects the one server that runs a provider's bridges. The
// holder renews lease_until with a single conditional upsert, any server
// takes over a lease that expired, and the clock is the database's. Unlike
// a session advisory lock it needs no session state, so it holds through
// PgBouncer in any pool mode.
type supervisorLease struct {
	db       dbExecutor
	provider string
	owner    string
	ttl      time.Duration
}

func newSupervisorOwnerID() string {
	host, _ := os.Hostname()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s/%d/%s", host, os.Getpid(), hex.EncodeToString(b))
}

// acquire takes the lease when it is free or expired and renews it when held.
func (l *supervisorLease) acquire(ctx context.Context) (bool, error) {
	var owner string
	err := l.db.QueryRow(ctx, `INSERT INTO cloud_agent_supervisor_lease AS l (provider, owner_id, lease_until)
		VALUES ($1, $2, now() + make_interval(secs => $3))
		ON CONFLICT (provider) DO UPDATE SET owner_id = excluded.owner_id, lease_until = excluded.lease_until
		WHERE l.owner_id = excluded.owner_id OR l.lease_until < now()
		RETURNING owner_id`, l.provider, l.owner, l.ttl.Seconds()).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// release ends a held lease so another server can take over at once.
func (l *supervisorLease) release(ctx context.Context) error {
	_, err := l.db.Exec(ctx, `UPDATE cloud_agent_supervisor_lease SET lease_until = now() WHERE provider = $1 AND owner_id = $2`, l.provider, l.owner)
	return err
}

// lead runs run while this server holds the lease, renewing it every
// renewEvery. A renewal that fails or times out stops run before returning
// to the loop, well inside the lease, so two servers never run it at once;
// writes that matter are also fenced by the lease (saveOMAJournal).
func (l *supervisorLease) lead(ctx context.Context, renewEvery time.Duration, run func(context.Context)) {
	var stop context.CancelFunc
	var done chan struct{}
	stopLeading := func() {
		if stop != nil {
			stop()
			<-done
			stop, done = nil, nil
		}
	}
	defer func() {
		stopLeading()
		releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = l.release(releaseCtx)
	}()
	for ctx.Err() == nil {
		renewCtx, cancel := context.WithTimeout(ctx, renewEvery)
		held, err := l.acquire(renewCtx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if done != nil {
			select {
			case <-done:
				// run returned on its own; it starts again below.
				stop()
				stop, done = nil, nil
			default:
			}
		}
		switch {
		case !held && stop != nil:
			slog.Warn("supervisor lease lost; stopping bridges", "provider", l.provider, "owner_id", l.owner, "error", err)
			stopLeading()
		case !held && err != nil:
			slog.Warn("supervisor lease unavailable", "provider", l.provider, "error", err)
		case held && stop == nil:
			slog.Info("supervisor lease acquired; running bridges", "provider", l.provider, "owner_id", l.owner)
			leadCtx, cancelLead := context.WithCancel(ctx)
			stop, done = cancelLead, make(chan struct{})
			go func(done chan struct{}) {
				defer close(done)
				run(leadCtx)
			}(done)
		}
		select {
		case <-ctx.Done():
		case <-time.After(renewEvery):
		}
	}
}

const (
	omaLeaseTTL   = 15 * time.Second
	omaLeaseRenew = 3 * time.Second
)

// RunOMAConnections runs the server's share of Open Managed Agents bridges:
// the server holding the provider's lease runs one bridge per enabled
// connection; the others wait to take over. Each journal lives encrypted in
// cloud_agent_connection, so the next leader resumes it.
func (h *Handler) RunOMAConnections(ctx context.Context, serverURL string) {
	if h.VCSSecretBox == nil {
		return
	}
	lease := &supervisorLease{db: h.DB, provider: omaruntime.Provider, owner: newSupervisorOwnerID(), ttl: omaLeaseTTL}
	lease.lead(ctx, omaLeaseRenew, func(ctx context.Context) { h.superviseOMA(ctx, serverURL, lease.owner) })
}

type omaBridgeRun struct {
	revision  int64
	startedAt time.Time
	cancel    context.CancelFunc
	done      chan error
}

const omaRestartBase = 10 * time.Second

// omaHealthyRun is how long a bridge must run for its exit to count as an
// outage of its own, not part of a streak of failures.
var omaHealthyRun = time.Minute

// omaRestarts paces the restarts of bridges that keep ending, per workspace:
// the wait doubles with each failure in a row, up to 320 s, and starts over
// once a bridge ran healthily.
type omaRestarts struct {
	failures map[string]int
	retryAt  map[string]time.Time
}

func newOMARestarts() *omaRestarts {
	return &omaRestarts{failures: map[string]int{}, retryAt: map[string]time.Time{}}
}

func (r *omaRestarts) failed(ws string, now time.Time) {
	r.failures[ws]++
	r.retryAt[ws] = now.Add(omaRestartBase << min(r.failures[ws]-1, 5))
}

// exited records a bridge that ended after running for ranFor. One that ran
// healthily restarts at once and clears the streak.
func (r *omaRestarts) exited(ws string, ranFor time.Duration, now time.Time) {
	if ranFor >= omaHealthyRun {
		delete(r.failures, ws)
		delete(r.retryAt, ws)
		return
	}
	r.failed(ws, now)
}

func (r *omaRestarts) waiting(ws string, now time.Time) bool { return now.Before(r.retryAt[ws]) }

// reapExitedOMA settles a bridge that ended on its own: it releases the
// bridge's context, records the error and schedules the restart.
func (h *Handler) reapExitedOMA(ctx context.Context, ws string, run omaBridgeRun, err error, restarts *omaRestarts) {
	run.cancel()
	message := "execution service stopped; retrying"
	if err != nil {
		slog.WarnContext(ctx, "OMA bridge stopped", "workspace_id", ws, "error", err)
		message = "remote execution unavailable; retrying"
	}
	_, _ = h.DB.Exec(ctx, `UPDATE cloud_agent_connection SET status='error',last_error=$2 WHERE provider=$3 AND workspace_id=$1 AND revision=$4`, ws, message, omaruntime.Provider, run.revision)
	restarts.exited(ws, time.Since(run.startedAt), time.Now())
}

// superviseOMA starts, restarts and stops bridges to match the enabled
// connections until ctx ends or the database fails.
func (h *Handler) superviseOMA(ctx context.Context, serverURL, owner string) {
	runs := map[string]omaBridgeRun{}
	restarts := newOMARestarts()
	defer func() {
		for _, run := range runs {
			run.cancel()
			<-run.done
		}
	}()
	for ctx.Err() == nil {
		desired, err := h.syncOMATickets(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.WarnContext(ctx, "OMA supervisor cannot read connections", "error", err)
			}
			return
		}
		for ws, run := range runs {
			if desired[ws] != run.revision {
				run.cancel()
				<-run.done
				delete(runs, ws)
				slog.InfoContext(ctx, "OMA bridge stopped", "workspace_id", ws, "revision", run.revision)
				continue
			}
			select {
			case err := <-run.done:
				h.reapExitedOMA(ctx, ws, run, err, restarts)
				delete(runs, ws)
			default:
			}
		}
		h.cleanupInactiveOMA(ctx)
		for ws, rev := range desired {
			if _, ok := runs[ws]; ok || restarts.waiting(ws, time.Now()) {
				continue
			}
			run, err := h.startOMABridge(ctx, serverURL, owner, ws, rev)
			if err != nil {
				_, _ = h.DB.Exec(ctx, `UPDATE cloud_agent_connection SET status='error',last_error='invalid execution configuration' WHERE provider=$2 AND workspace_id=$1 AND revision=$3`, ws, omaruntime.Provider, rev)
				restarts.failed(ws, time.Now())
				continue
			}
			runs[ws] = run
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

// syncOMATickets keeps the bridge credentials of enabled connections whose
// owner is still an admin from expiring, revokes every other one, and
// returns the connections that should run, by revision.
func (h *Handler) syncOMATickets(ctx context.Context) (map[string]int64, error) {
	if _, err := h.DB.Exec(ctx, `UPDATE daemon_token d SET expires_at=now()+interval '1 hour' FROM cloud_agent_connection c JOIN member m ON m.workspace_id=c.workspace_id AND m.user_id=c.owner_id WHERE c.provider=$1 AND d.id=c.token_id AND c.enabled AND m.role IN ('owner','admin') AND d.expires_at<now()+interval '30 minutes'`, omaruntime.Provider); err != nil {
		return nil, err
	}
	revoked, err := h.DB.Query(ctx, `DELETE FROM daemon_token d USING cloud_agent_connection c WHERE c.provider=$1 AND d.id=c.token_id AND (NOT c.enabled OR NOT EXISTS(SELECT 1 FROM member m WHERE m.workspace_id=c.workspace_id AND m.user_id=c.owner_id AND m.role IN ('owner','admin'))) RETURNING d.token_hash`, omaruntime.Provider)
	if err != nil {
		return nil, err
	}
	for revoked.Next() {
		var hash string
		if revoked.Scan(&hash) == nil {
			h.invalidateDaemonTicket(ctx, hash)
		}
	}
	revoked.Close()
	rows, err := h.DB.Query(ctx, `SELECT c.workspace_id::text, c.revision FROM cloud_agent_connection c JOIN member m ON m.workspace_id=c.workspace_id AND m.user_id=c.owner_id WHERE c.provider=$1 AND c.enabled AND m.role IN ('owner','admin')`, omaruntime.Provider)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	desired := map[string]int64{}
	for rows.Next() {
		var ws string
		var rev int64
		if err := rows.Scan(&ws, &rev); err != nil {
			return nil, err
		}
		desired[ws] = rev
	}
	return desired, rows.Err()
}

func (h *Handler) startOMABridge(ctx context.Context, serverURL, owner, ws string, rev int64) (omaBridgeRun, error) {
	cfg, _, _, _, err := h.readOMASettings(ctx, ws)
	if err != nil {
		return omaBridgeRun{}, err
	}
	mcpURL := omaMulticaMCPURL(os.Getenv("MULTICA_PUBLIC_URL"))
	if mcpURL == "" {
		slog.WarnContext(ctx, "MULTICA_PUBLIC_URL is not set: OMA sessions get no Multica MCP tools", "workspace_id", ws)
	}
	bridge, err := omaruntime.NewBridge(omaruntime.BridgeConfig{
		WorkspaceID: ws, DaemonID: omaDaemonID(ws), Name: cfg.Name,
		MulticaURL: serverURL, MulticaTicket: cfg.MulticaTicket, Conn: cfg.Connection, MulticaMCPURL: mcpURL,
		LoadJournal: func(ctx context.Context) ([]byte, error) { return h.loadOMAJournal(ctx, ws) },
		SaveJournal: func(ctx context.Context, raw []byte) error { return h.saveOMAJournal(ctx, ws, rev, owner, raw) },
		OnReady:     func(ctx context.Context, runtimeID string) error { return h.omaReady(ctx, ws, rev, runtimeID) },
	})
	if err != nil {
		return omaBridgeRun{}, err
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	_, _ = h.DB.Exec(ctx, `UPDATE cloud_agent_connection SET status='starting',last_error='' WHERE provider=$2 AND workspace_id=$1 AND revision=$3`, ws, omaruntime.Provider, rev)
	slog.InfoContext(ctx, "OMA bridge started", "workspace_id", ws, "revision", rev, "owner_id", owner)
	go func() { done <- bridge.Run(runCtx) }()
	return omaBridgeRun{revision: rev, startedAt: time.Now(), cancel: cancel, done: done}, nil
}

// omaMulticaMCPURL is the Multica MCP endpoint as OMA reaches it, from the
// server's public URL. The bridge itself talks to the server over loopback.
func omaMulticaMCPURL(publicURL string) string {
	publicURL = normalizePublicURL(publicURL)
	if publicURL == "" {
		return ""
	}
	return publicURL + "/api/mcp"
}

func (h *Handler) loadOMAJournal(ctx context.Context, ws string) ([]byte, error) {
	var encrypted string
	if err := h.DB.QueryRow(ctx, `SELECT journal_encrypted FROM cloud_agent_connection WHERE provider=$2 AND workspace_id=$1`, ws, omaruntime.Provider).Scan(&encrypted); err != nil {
		return nil, err
	}
	if encrypted == "" {
		return nil, nil
	}
	raw, err := h.openVCSSecret(encrypted)
	return []byte(raw), err
}

// errOMAJournalFenced means the bridge no longer owns the journal: the
// connection changed, stopped, or this server lost the lease.
var errOMAJournalFenced = errors.New("OMA journal write refused: the connection changed or this server lost the supervisor lease")

// saveOMAJournal writes a bridge's journal only while the connection is the
// revision the bridge started with and this server holds the lease.
func (h *Handler) saveOMAJournal(ctx context.Context, ws string, rev int64, owner string, raw []byte) error {
	encrypted, err := h.sealVCSSecret(string(raw))
	if err != nil {
		return err
	}
	tag, err := h.DB.Exec(ctx, `UPDATE cloud_agent_connection c SET journal_encrypted=$3
		WHERE c.provider=$5 AND c.workspace_id=$1 AND c.revision=$2 AND c.enabled
		AND EXISTS(SELECT 1 FROM cloud_agent_supervisor_lease l WHERE l.provider=$5 AND l.owner_id=$4 AND l.lease_until>now())`, ws, rev, encrypted, owner, omaruntime.Provider)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errOMAJournalFenced
	}
	return nil
}

// omaReady shares the registered runtime with the workspace and marks the
// connection online.
func (h *Handler) omaReady(ctx context.Context, ws string, rev int64, runtimeID string) error {
	if _, err := h.DB.Exec(ctx, `UPDATE agent_runtime SET visibility='public',owner_id=(SELECT owner_id FROM cloud_agent_connection WHERE provider=$3 AND workspace_id=$2) WHERE id=$1 AND workspace_id=$2`, runtimeID, ws, omaruntime.Provider); err != nil {
		return fmt.Errorf("cannot publish managed runtime")
	}
	_, err := h.DB.Exec(ctx, `UPDATE cloud_agent_connection SET status='online',last_error='' WHERE provider=$3 AND workspace_id=$1 AND revision=$2`, ws, rev, omaruntime.Provider)
	return err
}
