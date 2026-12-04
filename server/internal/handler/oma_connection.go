package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/omaruntime"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// The Open Managed Agents connection follows the Qoder one: one encrypted
// cloud_agent_connection row per workspace, whose bridge the server runs.
// Unlike Qoder, the bridges are supervised under a lease row
// (oma_supervisor.go), and connection writes are fenced by the row's
// revision instead of a step lock: a bridge started for an older revision
// can no longer write its journal.

const (
	omaDaemonPrefix = "oma-managed-"
	// omaConnectionLockSeed keys the per-workspace pg_advisory_xact_lock that
	// serializes connection writes.
	omaConnectionLockSeed = 29
	defaultOMAConcurrency = 3
)

// omaSettings is what config_encrypted holds.
type omaSettings struct {
	omaruntime.Connection
	Name string `json:"name"`
	// MulticaTicket is the bridge's daemon token.
	MulticaTicket string `json:"multica_token,omitempty"`
}

type omaSettingsView struct {
	Configured     bool   `json:"configured"`
	Available      bool   `json:"available"`
	Name           string `json:"name"`
	BaseURL        string `json:"base_url"`
	EnvironmentID  string `json:"environment_id"`
	GitGatewayURL  string `json:"git_gateway_url"`
	HasAPIKey      bool   `json:"has_api_key"`
	MaxConcurrency int    `json:"max_concurrency"`
	Enabled        bool   `json:"enabled"`
	Status         string `json:"status"`
	LastError      string `json:"last_error"`
	// RuntimeID is the connection's runtime, empty until its bridge registers.
	RuntimeID  string `json:"runtime_id"`
	ActiveRuns int    `json:"active_runs"`
	QueuedRuns int    `json:"queued_runs"`
}

func omaDaemonID(ws string) string { return omaDaemonPrefix + ws }

func (h *Handler) readOMASettings(ctx context.Context, ws string) (omaSettings, bool, string, string, error) {
	var encrypted, status, lastError string
	var enabled bool
	err := h.DB.QueryRow(ctx, `SELECT config_encrypted, enabled, status, last_error FROM cloud_agent_connection WHERE provider=$2 AND workspace_id=$1`, ws, omaruntime.Provider).Scan(&encrypted, &enabled, &status, &lastError)
	if err != nil {
		return omaSettings{}, false, "", "", err
	}
	raw, err := h.openVCSSecret(encrypted)
	if err != nil {
		return omaSettings{}, false, "", "", fmt.Errorf("cannot decrypt Open Managed Agents configuration")
	}
	var cfg omaSettings
	err = json.Unmarshal([]byte(raw), &cfg)
	return cfg, enabled, status, lastError, err
}

func (h *Handler) GetOMAConnection(w http.ResponseWriter, r *http.Request) {
	ws, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace_id")
	if !ok {
		return
	}
	view := omaSettingsView{Available: h.VCSSecretBox != nil}
	if !view.Available {
		writeJSON(w, 200, view)
		return
	}
	wsID := uuidToString(ws)
	cfg, enabled, status, lastError, err := h.readOMASettings(r.Context(), wsID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, 200, view)
		return
	}
	if err != nil {
		writeError(w, 500, "cannot read Open Managed Agents configuration")
		return
	}
	var online bool
	_ = h.DB.QueryRow(r.Context(), `SELECT id::text, last_seen_at>now()-interval '45 seconds' AND status='online' FROM agent_runtime WHERE workspace_id=$1 AND provider=$2 AND daemon_id=$3`, ws, omaruntime.Provider, omaDaemonID(wsID)).Scan(&view.RuntimeID, &online)
	if status == "online" && enabled && !online {
		status = "offline"
	}
	view.Configured = true
	view.Name = cfg.Name
	view.BaseURL = cfg.BaseURL
	view.EnvironmentID = cfg.EnvironmentID
	view.GitGatewayURL = cfg.GitGatewayURL
	view.HasAPIKey = cfg.APITicket != ""
	view.MaxConcurrency = cfg.MaxConcurrency
	view.Enabled = enabled
	view.Status = status
	view.LastError = lastError
	_ = h.DB.QueryRow(r.Context(), `SELECT count(*) FILTER (WHERE t.status IN ('dispatched','running')), count(*) FILTER (WHERE t.status='queued') FROM agent_task_queue t JOIN agent_runtime rt ON rt.id=t.runtime_id WHERE rt.workspace_id=$1 AND rt.provider=$2 AND rt.daemon_id=$3 AND t.status IN ('queued','dispatched','running')`, ws, omaruntime.Provider, omaDaemonID(wsID)).Scan(&view.ActiveRuns, &view.QueuedRuns)
	writeJSON(w, 200, view)
}

// omaInput reads a connection from the request. A blank api_key keeps the
// saved one, so the key never has to leave the server again, but only while
// the base URL stays the saved one.
func (h *Handler) omaInput(w http.ResponseWriter, r *http.Request, ws string) (omaSettings, bool) {
	if h.VCSSecretBox == nil {
		writeError(w, 503, "Open Managed Agents requires MULTICA_VCS_SECRET_KEY on the server")
		return omaSettings{}, false
	}
	var req struct {
		Name           string `json:"name"`
		BaseURL        string `json:"base_url"`
		APITicket      string `json:"api_key"`
		EnvironmentID  string `json:"environment_id"`
		GitGatewayURL  string `json:"git_gateway_url"`
		MaxConcurrency int    `json:"max_concurrency"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeError(w, 400, "invalid Open Managed Agents configuration")
		return omaSettings{}, false
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		writeError(w, 400, "configuration must contain one JSON object")
		return omaSettings{}, false
	}
	saved, _, _, _, err := h.readOMASettings(r.Context(), ws)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 500, "cannot read Open Managed Agents configuration")
		return omaSettings{}, false
	}
	cfg := omaSettings{Name: strings.TrimSpace(req.Name), MulticaTicket: saved.MulticaTicket, Connection: omaruntime.Connection{
		BaseURL:        strings.TrimRight(strings.TrimSpace(req.BaseURL), "/"),
		APITicket:      strings.TrimSpace(req.APITicket),
		EnvironmentID:  strings.TrimSpace(req.EnvironmentID),
		GitGatewayURL:  strings.TrimSpace(req.GitGatewayURL),
		MaxConcurrency: req.MaxConcurrency,
	}}
	if cfg.Name == "" {
		cfg.Name = "Open Managed Agents"
	}
	if cfg.APITicket == "" {
		// The saved key goes only to the base URL it was saved with.
		if saved.APITicket != "" && cfg.BaseURL != saved.BaseURL {
			writeError(w, 400, "enter the OMA API key again to use a different base URL")
			return omaSettings{}, false
		}
		cfg.APITicket = saved.APITicket
	}
	if cfg.MaxConcurrency == 0 {
		cfg.MaxConcurrency = defaultOMAConcurrency
	}
	if strings.ContainsAny(cfg.APITicket, "\r\n\t ") {
		writeError(w, 400, "OMA API key must not contain whitespace")
		return omaSettings{}, false
	}
	if err := cfg.Validate(); err != nil {
		writeError(w, 400, err.Error())
		return omaSettings{}, false
	}
	return cfg, true
}

// checkOMAEnvironment confirms the key can read the environment. Its errors
// name the HTTP status only, never the response.
func checkOMAEnvironment(ctx context.Context, conn omaruntime.Connection) error {
	client, err := omaruntime.NewClient(conn.BaseURL, conn.APITicket)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return client.CheckEnvironment(ctx, conn.EnvironmentID)
}

// CheckOMAConnection validates a connection against OMA without saving it.
func (h *Handler) CheckOMAConnection(w http.ResponseWriter, r *http.Request) {
	ws, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace_id")
	if !ok {
		return
	}
	cfg, ok := h.omaInput(w, r, uuidToString(ws))
	if !ok {
		return
	}
	if err := checkOMAEnvironment(r.Context(), cfg.Connection); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// SaveOMAConnection connects the workspace or changes its connection after
// checking the environment with OMA. A stopped connection stays stopped;
// ResumeOMAConnection starts it. The runtime is keyed by the workspace, so
// it keeps its ID and its agents whatever the settings become.
func (h *Handler) SaveOMAConnection(w http.ResponseWriter, r *http.Request) {
	ws, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace_id")
	if !ok {
		return
	}
	user, ok := requireUserID(w, r)
	if !ok {
		return
	}
	wsID := uuidToString(ws)
	cfg, ok := h.omaInput(w, r, wsID)
	if !ok {
		return
	}
	if err := checkOMAEnvironment(r.Context(), cfg.Connection); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		writeError(w, 500, "cannot save Open Managed Agents configuration")
		return
	}
	defer tx.Rollback(r.Context())
	if _, err = tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1,$2))`, wsID, omaConnectionLockSeed); err != nil {
		writeError(w, 500, "cannot lock Open Managed Agents configuration")
		return
	}
	if refused := h.refuseOMAChangeWhileRunning(w, r.Context(), tx, ws); refused {
		return
	}
	revokedHash, tokenID, err := h.rotateOMATicket(r.Context(), tx, ws, &cfg)
	if err != nil {
		writeError(w, 500, "cannot create service credential")
		return
	}
	raw, _ := json.Marshal(cfg)
	encrypted, err := h.sealVCSSecret(string(raw))
	if err != nil {
		writeError(w, 500, "cannot encrypt Open Managed Agents configuration")
		return
	}
	_, err = tx.Exec(r.Context(), `INSERT INTO cloud_agent_connection(workspace_id,provider,owner_id,token_id,config_encrypted) VALUES($1,$5,$2,$3,$4)
		ON CONFLICT(workspace_id,provider) DO UPDATE SET owner_id=excluded.owner_id,token_id=excluded.token_id,config_encrypted=excluded.config_encrypted,revision=cloud_agent_connection.revision+1,
		status=CASE WHEN cloud_agent_connection.enabled THEN 'starting' ELSE cloud_agent_connection.status END,last_error='',updated_at=now()`, ws, parseUUID(user), tokenID, encrypted, omaruntime.Provider)
	if err != nil || tx.Commit(r.Context()) != nil {
		writeError(w, 500, "cannot save Open Managed Agents configuration")
		return
	}
	h.invalidateDaemonTicket(r.Context(), revokedHash)
	h.GetOMAConnection(w, r)
}

// ResumeOMAConnection starts a stopped connection with a new bridge credential.
func (h *Handler) ResumeOMAConnection(w http.ResponseWriter, r *http.Request) {
	ws, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace_id")
	if !ok {
		return
	}
	user, ok := requireUserID(w, r)
	if !ok {
		return
	}
	wsID := uuidToString(ws)
	if h.VCSSecretBox == nil {
		writeError(w, 503, "Open Managed Agents requires MULTICA_VCS_SECRET_KEY on the server")
		return
	}
	cfg, _, _, _, err := h.readOMASettings(r.Context(), wsID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 404, "Open Managed Agents is not connected")
		return
	}
	if err != nil {
		writeError(w, 500, "cannot read Open Managed Agents configuration")
		return
	}
	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		writeError(w, 500, "cannot resume Open Managed Agents")
		return
	}
	defer tx.Rollback(r.Context())
	if _, err = tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtextextended($1,$2))`, wsID, omaConnectionLockSeed); err != nil {
		writeError(w, 500, "cannot lock Open Managed Agents configuration")
		return
	}
	revokedHash, tokenID, err := h.rotateOMATicket(r.Context(), tx, ws, &cfg)
	if err != nil {
		writeError(w, 500, "cannot create service credential")
		return
	}
	raw, _ := json.Marshal(cfg)
	encrypted, err := h.sealVCSSecret(string(raw))
	if err != nil {
		writeError(w, 500, "cannot encrypt Open Managed Agents configuration")
		return
	}
	_, err = tx.Exec(r.Context(), `UPDATE cloud_agent_connection SET owner_id=$2,token_id=$3,config_encrypted=$4,enabled=true,revision=revision+1,status='starting',last_error='',updated_at=now() WHERE provider=$5 AND workspace_id=$1`, ws, parseUUID(user), tokenID, encrypted, omaruntime.Provider)
	if err != nil || tx.Commit(r.Context()) != nil {
		writeError(w, 500, "cannot resume Open Managed Agents")
		return
	}
	h.invalidateDaemonTicket(r.Context(), revokedHash)
	h.GetOMAConnection(w, r)
}

// StopOMAConnection pauses an idle connection and revokes its bridge
// credential, keeping its settings for ResumeOMAConnection.
func (h *Handler) StopOMAConnection(w http.ResponseWriter, r *http.Request) {
	ws, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace_id")
	if !ok {
		return
	}
	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		writeError(w, 500, "cannot stop Open Managed Agents")
		return
	}
	defer tx.Rollback(r.Context())
	revokedHash, ok := h.stopOMAInTx(w, r.Context(), tx, ws)
	if !ok {
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeError(w, 500, "cannot stop Open Managed Agents")
		return
	}
	h.invalidateDaemonTicket(r.Context(), revokedHash)
	h.GetOMAConnection(w, r)
}

// stopOMAInTx disables the connection and revokes its credential unless
// tasks run on its runtime. On false a response was written.
func (h *Handler) stopOMAInTx(w http.ResponseWriter, ctx context.Context, tx pgx.Tx, ws pgtype.UUID) (string, bool) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,$2))`, uuidToString(ws), omaConnectionLockSeed); err != nil {
		writeError(w, 500, "cannot lock Open Managed Agents configuration")
		return "", false
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM cloud_agent_connection WHERE provider=$2 AND workspace_id=$1)`, ws, omaruntime.Provider).Scan(&exists); err != nil {
		writeError(w, 500, "cannot check Open Managed Agents connection")
		return "", false
	}
	if !exists {
		writeError(w, 404, "Open Managed Agents is not connected")
		return "", false
	}
	if active, err := h.omaTasksActive(ctx, tx, ws); err != nil || active {
		if err != nil {
			writeError(w, 500, "cannot check active Open Managed Agents tasks")
		} else {
			writeError(w, 409, "wait for or cancel active Open Managed Agents tasks first")
		}
		return "", false
	}
	var revokedHash string
	_ = tx.QueryRow(ctx, `SELECT d.token_hash FROM daemon_token d JOIN cloud_agent_connection c ON c.token_id=d.id AND c.provider=$2 WHERE c.workspace_id=$1`, ws, omaruntime.Provider).Scan(&revokedHash)
	if _, err := tx.Exec(ctx, `DELETE FROM daemon_token WHERE id IN (SELECT token_id FROM cloud_agent_connection WHERE provider=$2 AND workspace_id=$1)`, ws, omaruntime.Provider); err != nil {
		writeError(w, 500, "cannot revoke runtime credential")
		return "", false
	}
	if _, err := tx.Exec(ctx, `UPDATE cloud_agent_connection SET enabled=false,revision=revision+1,status='stopped',last_error='' WHERE provider=$2 AND workspace_id=$1`, ws, omaruntime.Provider); err != nil {
		writeError(w, 500, "cannot stop Open Managed Agents")
		return "", false
	}
	return revokedHash, true
}

func (h *Handler) omaTasksActive(ctx context.Context, tx pgx.Tx, ws pgtype.UUID) (bool, error) {
	var active bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM agent_task_queue t JOIN agent_runtime rt ON rt.id=t.runtime_id WHERE rt.workspace_id=$1 AND rt.provider=$2 AND rt.daemon_id=$3 AND t.status IN ('running','dispatched'))`, ws, omaruntime.Provider, omaDaemonID(uuidToString(ws))).Scan(&active)
	return active, err
}

// refuseOMAChangeWhileRunning refuses a settings change while tasks run or
// the journal still holds sessions, which belong to the old settings.
func (h *Handler) refuseOMAChangeWhileRunning(w http.ResponseWriter, ctx context.Context, tx pgx.Tx, ws pgtype.UUID) bool {
	active, err := h.omaTasksActive(ctx, tx, ws)
	if err != nil {
		writeError(w, 500, "cannot check active Open Managed Agents tasks")
		return true
	}
	if active {
		writeError(w, 409, "wait for active Open Managed Agents tasks to finish before changing configuration")
		return true
	}
	var encrypted string
	if err := tx.QueryRow(ctx, `SELECT journal_encrypted FROM cloud_agent_connection WHERE provider=$2 AND workspace_id=$1`, ws, omaruntime.Provider).Scan(&encrypted); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 500, "cannot read execution state")
		return true
	}
	if encrypted == "" {
		return false
	}
	raw, err := h.openVCSSecret(encrypted)
	if err != nil {
		writeError(w, 500, "cannot read execution state")
		return true
	}
	j, err := omaruntime.DecodeJournal([]byte(raw))
	if err != nil {
		writeError(w, 500, "cannot read execution state")
		return true
	}
	if len(j.Runs) > 0 || len(j.Cleanup) > 0 || len(j.Unresolved) > 0 {
		writeError(w, 409, "wait for Open Managed Agents execution cleanup before changing configuration")
		return true
	}
	return false
}

// rotateOMATicket replaces the connection's daemon token with a new one,
// stored in cfg, and returns the old token's hash.
func (h *Handler) rotateOMATicket(ctx context.Context, tx pgx.Tx, ws pgtype.UUID, cfg *omaSettings) (string, pgtype.UUID, error) {
	var revokedHash string
	_ = tx.QueryRow(ctx, `SELECT d.token_hash FROM daemon_token d JOIN cloud_agent_connection c ON c.token_id=d.id AND c.provider=$2 WHERE c.workspace_id=$1`, ws, omaruntime.Provider).Scan(&revokedHash)
	if _, err := tx.Exec(ctx, `DELETE FROM daemon_token WHERE id IN (SELECT token_id FROM cloud_agent_connection WHERE provider=$2 AND workspace_id=$1)`, ws, omaruntime.Provider); err != nil {
		return "", pgtype.UUID{}, err
	}
	rawTicket, err := auth.GenerateDaemonToken()
	if err != nil {
		return "", pgtype.UUID{}, err
	}
	pat, err := h.Queries.WithTx(tx).CreateDaemonToken(ctx, db.CreateDaemonTokenParams{WorkspaceID: ws, DaemonID: omaDaemonID(uuidToString(ws)), TicketHash: auth.HashToken(rawTicket), ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true}})
	if err != nil {
		return "", pgtype.UUID{}, err
	}
	cfg.MulticaTicket = rawTicket
	return revokedHash, pat.ID, nil
}

func (h *Handler) invalidateDaemonTicket(ctx context.Context, hash string) {
	if hash != "" {
		h.DaemonTokenCache.Invalidate(ctx, hash)
	}
}

// ListOMAAgents lists the OMA agents the saved key can read, to bind a
// Multica agent to one.
func (h *Handler) ListOMAAgents(w http.ResponseWriter, r *http.Request) {
	ws, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "workspace_id")
	if !ok {
		return
	}
	if h.QoderRateLimiter != nil && !h.QoderRateLimiter.Allow(r.Context(), "oma-catalog:"+uuidToString(ws)) {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "OMA catalog request limit reached")
		return
	}
	cfg, _, _, _, err := h.readOMASettings(r.Context(), uuidToString(ws))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 409, "connect Open Managed Agents first")
		return
	}
	if err != nil {
		writeError(w, 500, "cannot read Open Managed Agents configuration")
		return
	}
	client, err := omaruntime.NewClient(cfg.BaseURL, cfg.APITicket)
	if err != nil {
		writeError(w, 500, "invalid Open Managed Agents configuration")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	agents, err := client.ListAgents(ctx)
	if err != nil {
		writeError(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": agents})
}

// validateOMAAgentConfig checks a Multica agent's runtime_config binding and
// that the workspace's OMA key can read the agent it names.
func (h *Handler) validateOMAAgentConfig(ctx context.Context, ws pgtype.UUID, raw []byte) error {
	binding, err := omaruntime.ParseAgentConfig(raw)
	if err != nil {
		return err
	}
	cfg, _, _, _, err := h.readOMASettings(ctx, uuidToString(ws))
	if err != nil {
		return fmt.Errorf("connect Open Managed Agents before binding an agent to it")
	}
	client, err := omaruntime.NewClient(cfg.BaseURL, cfg.APITicket)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return client.CheckAgent(ctx, binding.OMAAgentID)
}

// validateOMAModel checks that the workspace's OMA has the model a Multica
// agent names, so an agent that would fail every run is not saved. OMA keeps
// a model as a model card, found by the model's ID.
func (h *Handler) validateOMAModel(ctx context.Context, ws pgtype.UUID, model string) error {
	cfg, _, _, _, err := h.readOMASettings(ctx, uuidToString(ws))
	if err != nil {
		return fmt.Errorf("connect Open Managed Agents before choosing a model for an agent on it")
	}
	client, err := omaruntime.NewClient(cfg.BaseURL, cfg.APITicket)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ok, err := client.HasModel(ctx, model)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("Open Managed Agents has no model %q; use the ID of a model card in the OMA workspace, or clear the model to keep the OMA agent's own", model)
	}
	return nil
}
