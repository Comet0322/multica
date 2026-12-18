package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/inventory"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

var imageDigestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

type localSkillSnapshotInput struct {
	McpSupported json.RawMessage            `json:"mcp_supported"`
	McpServers   json.RawMessage            `json:"mcp_servers"`
	ImageDigest  string                     `json:"image_digest"`
	Generation   int64                      `json:"generation"`
	Supported    *bool                      `json:"supported"`
	Skills       []RuntimeLocalSkillSummary `json:"skills"`
}

// Raw fields distinguish absent legacy inventory from explicit nulls.
func (s *localSkillSnapshotInput) mcp(provider string) (pgtype.Bool, []byte, bool) {
	if s.McpSupported == nil && s.McpServers == nil {
		return pgtype.Bool{}, nil, true
	}
	var supported *bool
	var entries []struct {
		Name      string `json:"name"`
		Transport string `json:"transport"`
		Source    string `json:"source"`
		Enabled   *bool  `json:"enabled"`
	}
	dec := json.NewDecoder(bytes.NewReader(s.McpServers))
	dec.DisallowUnknownFields()
	if json.Unmarshal(s.McpSupported, &supported) != nil || supported == nil || dec.Decode(&entries) != nil || entries == nil || len(entries) > 256 {
		return pgtype.Bool{}, nil, false
	}
	servers := make([]inventory.Server, len(entries))
	for i, e := range entries {
		if e.Enabled == nil {
			return pgtype.Bool{}, nil, false
		}
		servers[i] = inventory.Server{Name: e.Name, Transport: e.Transport, Source: e.Source, Enabled: *e.Enabled}
	}
	if !inventory.Normalize(servers, *supported, provider) {
		return pgtype.Bool{}, nil, false
	}
	raw, err := json.Marshal(servers)
	return pgtype.Bool{Bool: *supported, Valid: true}, raw, err == nil
}

func (s *localSkillSnapshotInput) normalize(provider string) bool {
	if !imageDigestPattern.MatchString(s.ImageDigest) || s.Generation <= 0 || s.Supported == nil || s.Skills == nil || (!*s.Supported && len(s.Skills) > 0) {
		return false
	}
	// The daemon merges roots by key. Keep that identity intact across releases.
	sort.Slice(s.Skills, func(i, j int) bool { return s.Skills[i].Key < s.Skills[j].Key })
	for i, skill := range s.Skills {
		if skill.Provider != provider || strings.TrimSpace(skill.Name) == "" || strings.TrimSpace(skill.SourcePath) == "" || skill.FileCount < 1 ||
			skill.Key == "" || strings.TrimSpace(skill.Key) != skill.Key || path.Clean(skill.Key) != skill.Key || path.IsAbs(skill.Key) || strings.HasPrefix(skill.Key, "..") || skill.Key == "." ||
			(i > 0 && s.Skills[i-1].Key == skill.Key) {
			return false
		}
		switch skill.Root {
		case "", "provider", "universal", "plugin":
		default:
			return false
		}
	}
	return true
}

func (h *Handler) PublishLocalSkillSnapshot(w http.ResponseWriter, r *http.Request) {
	rt, ok := h.requireDaemonRuntimeAccess(w, r, chi.URLParam(r, "runtimeId"))
	if !ok {
		return
	}
	var body localSkillSnapshotInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF || !body.normalize(rt.Provider) {
		writeError(w, http.StatusBadRequest, "invalid runtime skill snapshot")
		return
	}
	mcpSupported, servers, valid := body.mcp(rt.Provider)
	if !valid {
		writeError(w, http.StatusBadRequest, "invalid MCP inventory")
		return
	}
	skills, err := json.Marshal(body.Skills)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid skills")
		return
	}
	verified, err := h.Queries.PublishRuntimeLocalSkillSnapshot(r.Context(), db.PublishRuntimeLocalSkillSnapshotParams{
		RuntimeID: rt.ID, WorkspaceID: rt.WorkspaceID, ImageDigest: body.ImageDigest, Generation: body.Generation,
		Supported: *body.Supported, Skills: skills, McpServers: servers, McpSupported: mcpSupported,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusConflict, "snapshot generation is older or conflicts with existing data")
		return
	}
	if err != nil {
		if !writeRequestCancellation(w, r, err) {
			writeError(w, http.StatusInternalServerError, "failed to persist runtime skill snapshot")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "generation": body.Generation, "verified_at": verified.Time})
}

// Only an absent snapshot may fall through to on-demand daemon discovery.
func (h *Handler) serveLocalSkillSnapshot(w http.ResponseWriter, r *http.Request, rt runtimeIDAndWorkspace, requestID string) bool {
	snapshot, err := h.Queries.GetRuntimeLocalSkillSnapshot(r.Context(), db.GetRuntimeLocalSkillSnapshotParams{
		RuntimeID: parseUUID(rt.runtimeID), WorkspaceID: parseUUID(rt.workspaceID),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if requestID == "" {
			return false
		}
		writeError(w, http.StatusNotFound, "request not found")
		return true
	}
	id := fmt.Sprintf("snapshot-%s-%d", rt.runtimeID, snapshot.Generation)
	if err == nil && requestID != "" && requestID != id {
		writeError(w, http.StatusNotFound, "request not found")
		return true
	}
	if err != nil {
		if !writeRequestCancellation(w, r, err) {
			writeError(w, http.StatusInternalServerError, "failed to load runtime skill snapshot")
		}
		return true
	}
	response := map[string]any{
		"id": id, "runtime_id": rt.runtimeID, "status": RuntimeLocalSkillCompleted,
		"created_at": snapshot.VerifiedAt.Time, "updated_at": snapshot.VerifiedAt.Time, "verified_at": snapshot.VerifiedAt.Time,
		"image_digest": snapshot.ImageDigest, "generation": snapshot.Generation,
		"supported": snapshot.Supported, "skills": json.RawMessage(snapshot.Skills),
	}
	if snapshot.McpSupported.Valid {
		response["mcp_supported"] = snapshot.McpSupported.Bool
		response["mcp_servers"] = json.RawMessage(snapshot.McpServers)
	}
	writeJSON(w, http.StatusOK, response)
	return true
}
