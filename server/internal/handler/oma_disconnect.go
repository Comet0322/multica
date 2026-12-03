package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/omaruntime"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// DisconnectOMAConnection removes the workspace's Open Managed Agents
// connection for good, in the same order as DisconnectQoderConnection: stop
// the bridge, stop its OMA sessions while the key still exists, then delete
// the connection and its runtime, unbinding the runtime's agents.
func (h *Handler) DisconnectOMAConnection(w http.ResponseWriter, r *http.Request) {
	ws, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace_id")
	if !ok {
		return
	}
	user, ok := requireUserID(w, r)
	if !ok {
		return
	}
	var req disconnectQoderRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	expected, ok := parseExpectedActiveAgentIDs(req.ExpectedActiveAgentIDs)
	if !ok {
		writeError(w, http.StatusBadRequest, "expected_active_agent_ids must be a list of valid UUIDs")
		return
	}
	wsID := uuidToString(ws)

	if !h.stopOMAForDisconnect(w, r, ws, expected) {
		return
	}
	if err := h.cleanupOMAJournal(r.Context(), wsID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		slog.Warn("OMA disconnect waiting on remote cleanup", "workspace_id", wsID, "error", err)
		writeError(w, http.StatusConflict, "Open Managed Agents is stopped and still stopping OMA sessions; retry shortly")
		return
	}

	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot disconnect Open Managed Agents")
		return
	}
	defer tx.Rollback(r.Context())
	if _, err = tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1,$2))`, wsID, omaConnectionLockSeed); err != nil {
		writeError(w, http.StatusInternalServerError, "cannot lock Open Managed Agents configuration")
		return
	}
	qtx := h.Queries.WithTx(tx)
	runtimeIDs, refused := h.checkOMADisconnectPlan(w, r.Context(), tx, qtx, ws, expected)
	if refused {
		return
	}
	teardowns := make([]service.RuntimeTeardownResult, 0, len(runtimeIDs))
	for _, runtimeID := range runtimeIDs {
		teardown, err := service.TeardownRuntime(r.Context(), qtx, runtimeID, service.RuntimeTeardownOptions{CancelNonTerminalTasks: true})
		if err != nil {
			if errors.Is(err, service.ErrRuntimeNotDrained) {
				writeError(w, http.StatusConflict, "Open Managed Agents still has tasks in flight; retry in a moment")
				return
			}
			slog.Error("OMA disconnect teardown failed", "runtime_id", uuidToString(runtimeID), "error", err)
			writeError(w, http.StatusInternalServerError, "cannot disconnect Open Managed Agents")
			return
		}
		if err := qtx.DeleteAgentRuntime(r.Context(), runtimeID); err != nil {
			writeError(w, http.StatusInternalServerError, "cannot disconnect Open Managed Agents")
			return
		}
		teardowns = append(teardowns, teardown)
	}
	tag, err := tx.Exec(r.Context(), `DELETE FROM cloud_agent_connection WHERE provider=$2 AND workspace_id=$1 AND journal_encrypted=''`, ws, omaruntime.Provider)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot disconnect Open Managed Agents")
		return
	}
	if tag.RowsAffected() == 0 {
		writeError(w, http.StatusConflict, "Open Managed Agents is stopped and still stopping OMA sessions; retry shortly")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, "cannot disconnect Open Managed Agents")
		return
	}
	for i, runtimeID := range runtimeIDs {
		h.NotifyRuntimeGone(uuidToString(runtimeID))
		h.publishRuntimeTeardown(r.Context(), teardowns[i], wsID, user)
	}
	slog.Info("Open Managed Agents disconnected", "workspace_id", wsID, "disconnected_by", user, "runtimes_removed", len(runtimeIDs))
	h.GetOMAConnection(w, r)
}

// stopOMAForDisconnect stops the connection after the stop checks plus the
// confirmed agent plan. On false a response was written.
func (h *Handler) stopOMAForDisconnect(w http.ResponseWriter, r *http.Request, ws pgtype.UUID, expected map[string]struct{}) bool {
	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot disconnect Open Managed Agents")
		return false
	}
	defer tx.Rollback(r.Context())
	revokedHash, ok := h.stopOMAInTx(w, r.Context(), tx, ws)
	if !ok {
		return false
	}
	if _, refused := h.checkOMADisconnectPlan(w, r.Context(), tx, h.Queries.WithTx(tx), ws, expected); refused {
		return false
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, "cannot stop Open Managed Agents")
		return false
	}
	h.invalidateDaemonTicket(r.Context(), revokedHash)
	return true
}

// checkOMADisconnectPlan locks the connection's runtime and refuses while
// tasks run on it or when its active agents differ from the confirmed set.
func (h *Handler) checkOMADisconnectPlan(w http.ResponseWriter, ctx context.Context, tx pgx.Tx, qtx *db.Queries, ws pgtype.UUID, expected map[string]struct{}) ([]pgtype.UUID, bool) {
	rows, err := tx.Query(ctx, `SELECT id FROM agent_runtime WHERE workspace_id=$1 AND provider=$2 AND daemon_id=$3 ORDER BY id FOR UPDATE`, ws, omaruntime.Provider, omaDaemonID(uuidToString(ws)))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot load Open Managed Agents runtime")
		return nil, true
	}
	runtimeIDs, err := pgx.CollectRows(rows, pgx.RowTo[pgtype.UUID])
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot load Open Managed Agents runtime")
		return nil, true
	}
	if active, err := h.omaTasksActive(ctx, tx, ws); err != nil || active {
		if err != nil {
			writeError(w, http.StatusInternalServerError, "cannot check active Open Managed Agents tasks")
		} else {
			writeError(w, http.StatusConflict, "wait for or cancel active Open Managed Agents tasks before disconnecting")
		}
		return nil, true
	}
	var agents []db.Agent
	for _, runtimeID := range runtimeIDs {
		bound, err := qtx.ListActiveAgentsByRuntimeForUpdate(ctx, runtimeID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "cannot check Open Managed Agents agents")
			return nil, true
		}
		agents = append(agents, bound...)
	}
	if !activeAgentSetMatches(agents, expected) {
		body := h.runtimeHasActiveAgentsResponse(agents)
		body["code"] = "runtime_delete_plan_changed"
		body["error"] = "the agents on Open Managed Agents changed; please review and confirm again."
		writeJSON(w, http.StatusConflict, body)
		return nil, true
	}
	return runtimeIDs, false
}

// cleanupInactiveOMA stops the OMA sessions of retired connections, which
// keep their journal until every session is stopped.
func (h *Handler) cleanupInactiveOMA(ctx context.Context) {
	rows, err := h.DB.Query(ctx, `SELECT c.workspace_id::text FROM cloud_agent_connection c WHERE c.provider=$1 AND c.journal_encrypted<>'' AND (NOT c.enabled OR NOT EXISTS(SELECT 1 FROM member m WHERE m.workspace_id=c.workspace_id AND m.user_id=c.owner_id AND m.role IN ('owner','admin')))`, omaruntime.Provider)
	if err != nil {
		return
	}
	var workspaces []string
	for rows.Next() {
		var ws string
		if rows.Scan(&ws) == nil {
			workspaces = append(workspaces, ws)
		}
	}
	rows.Close()
	for _, ws := range workspaces {
		cleanupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := h.cleanupOMAJournal(cleanupCtx, ws); errors.Is(err, omaruntime.ErrCleanupUnauthorized) {
			_, _ = h.DB.Exec(cleanupCtx, `UPDATE cloud_agent_connection SET status='error',last_error=$2 WHERE provider=$3 AND workspace_id=$1`, ws, omaruntime.ErrCleanupUnauthorized.Error(), omaruntime.Provider)
		}
		cancel()
	}
}

// cleanupOMAJournal fails the tasks of a stopped connection's runs, stops
// their sessions, and empties the journal once nothing is left to stop. The
// caller has stopped the connection, so no bridge writes the journal.
func (h *Handler) cleanupOMAJournal(ctx context.Context, ws string) error {
	cfg, _, _, _, err := h.readOMASettings(ctx, ws)
	if err != nil {
		return err
	}
	raw, err := h.loadOMAJournal(ctx, ws)
	if err != nil || len(raw) == 0 {
		return err
	}
	save := func(ctx context.Context, raw []byte) error {
		encrypted, err := h.sealVCSSecret(string(raw))
		if err != nil {
			return err
		}
		_, err = h.DB.Exec(ctx, `UPDATE cloud_agent_connection SET journal_encrypted=$2 WHERE provider=$3 AND workspace_id=$1`, ws, encrypted, omaruntime.Provider)
		return err
	}
	sessions, err := omaruntime.Open(ctx, cfg.Connection, func(context.Context) ([]byte, error) { return raw, nil }, save, omaruntime.Options{})
	if err != nil {
		return err
	}
	for _, run := range sessions.Runs() {
		id, err := util.ParseUUID(run.TaskID)
		if err != nil {
			return err
		}
		if _, err = h.TaskService.FailTask(ctx, id, "Open Managed Agents connection stopped", run.SessionID, "", "", "oma_execution", false, "", ""); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := sessions.Cancel(ctx, run); err != nil {
			return err
		}
	}
	if err := sessions.Cleanup(ctx); err != nil {
		return fmt.Errorf("remote cleanup pending: %w", err)
	}
	if cleanup, unresolved := sessions.Pending(); cleanup > 0 || unresolved > 0 {
		return fmt.Errorf("remote cleanup pending")
	}
	_, err = h.DB.Exec(ctx, `UPDATE cloud_agent_connection SET journal_encrypted='' WHERE provider=$2 AND workspace_id=$1`, ws, omaruntime.Provider)
	return err
}

// prepareOMAWorkspaceDeletion stops the workspace's connection and its OMA
// sessions before the workspace and its connection rows are deleted.
func (h *Handler) prepareOMAWorkspaceDeletion(ctx context.Context, ws string) error {
	tag, err := h.DB.Exec(ctx, `UPDATE cloud_agent_connection SET enabled=false,revision=revision+1,status='stopped' WHERE provider=$2 AND workspace_id=$1`, ws, omaruntime.Provider)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	return h.cleanupOMAJournal(ctx, ws)
}
