package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TaskUploadIntentResponse is one file an agent in a credential-less sandbox
// asked to have uploaded (see task_upload_intent). SettledAt, Outcome,
// ResultID and Note are empty until the bridge settles it.
type TaskUploadIntentResponse struct {
	ID         string  `json:"id"`
	Path       string  `json:"path"`
	TargetType string  `json:"target_type"`
	TargetID   *string `json:"target_id"`
	CreatedAt  string  `json:"created_at"`
	SettledAt  *string `json:"settled_at"`
	Outcome    *string `json:"outcome"`
	ResultID   *string `json:"result_id"`
	Note       *string `json:"note"`
}

func taskUploadIntentToResponse(i db.TaskUploadIntent) TaskUploadIntentResponse {
	return TaskUploadIntentResponse{
		ID: uuidToString(i.ID), Path: i.Path, TargetType: i.TargetType, TargetID: uuidToPtr(i.TargetID),
		CreatedAt: timestampToString(i.CreatedAt), SettledAt: timestampToPtr(i.SettledAt),
		Outcome: textToPtr(i.Outcome), ResultID: uuidToPtr(i.ResultID), Note: textToPtr(i.Note),
	}
}

// ListTaskUploadIntents — GET /api/daemon/tasks/{taskId}/upload-intents
//
// The uploads the task's agent recorded, oldest first, settled ones included.
// The bridge of an Open Managed Agents runtime reads them when the turn ends.
func (h *Handler) ListTaskUploadIntents(w http.ResponseWriter, r *http.Request) {
	task, ok := h.requireDaemonTaskAccess(w, r, chi.URLParam(r, "taskId"))
	if !ok {
		return
	}
	rows, err := h.Queries.ListTaskUploadIntents(r.Context(), task.ID)
	if err != nil {
		slog.Warn("list task upload intents failed", "task_id", uuidToString(task.ID), "error", err)
		writeError(w, http.StatusInternalServerError, "failed to list upload intents")
		return
	}
	out := make([]TaskUploadIntentResponse, len(rows))
	for i, row := range rows {
		out[i] = taskUploadIntentToResponse(row)
	}
	writeJSON(w, http.StatusOK, out)
}

type settleTaskUploadIntentRequest struct {
	Outcome  string `json:"outcome"`
	ResultID string `json:"result_id"`
	Note     string `json:"note"`
}

const maxUploadIntentNote = 500

// SettleTaskUploadIntent — POST /api/daemon/tasks/{taskId}/upload-intents/{intentId}/settle
//
// Records how an intent ended: uploaded (result_id names the attachment or
// skill) or skipped (note says why). The first outcome stays; settling an
// intent again returns it unchanged, so a bridge that lost the answer can ask
// again.
func (h *Handler) SettleTaskUploadIntent(w http.ResponseWriter, r *http.Request) {
	task, ok := h.requireDaemonTaskAccess(w, r, chi.URLParam(r, "taskId"))
	if !ok {
		return
	}
	intentID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "intentId"), "intent_id")
	if !ok {
		return
	}
	var req settleTaskUploadIntentRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Outcome != "uploaded" && req.Outcome != "skipped" {
		writeError(w, http.StatusBadRequest, "outcome must be uploaded or skipped")
		return
	}
	if len(req.Note) > maxUploadIntentNote {
		writeError(w, http.StatusBadRequest, "note is too long")
		return
	}
	params := db.SettleTaskUploadIntentParams{ID: intentID, TaskID: task.ID, Outcome: pgtype.Text{String: req.Outcome, Valid: true}}
	if req.ResultID != "" {
		resultID, ok := parseUUIDOrBadRequest(w, req.ResultID, "result_id")
		if !ok {
			return
		}
		params.ResultID = resultID
	}
	if req.Outcome == "uploaded" && !params.ResultID.Valid {
		writeError(w, http.StatusBadRequest, "result_id is required when the outcome is uploaded")
		return
	}
	if req.Note != "" {
		params.Note = pgtype.Text{String: req.Note, Valid: true}
	}
	row, err := h.Queries.SettleTaskUploadIntent(r.Context(), params)
	if errors.Is(err, pgx.ErrNoRows) {
		row, err = h.Queries.GetTaskUploadIntent(r.Context(), db.GetTaskUploadIntentParams{ID: intentID, TaskID: task.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "upload intent not found")
			return
		}
	}
	if err != nil {
		slog.Warn("settle task upload intent failed", "task_id", uuidToString(task.ID), "intent_id", uuidToString(intentID), "error", err)
		writeError(w, http.StatusInternalServerError, "failed to settle upload intent")
		return
	}
	writeJSON(w, http.StatusOK, taskUploadIntentToResponse(row))
}
