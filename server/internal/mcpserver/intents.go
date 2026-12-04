package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// OutputsDir is where an agent's sandbox keeps the files collected when its
// turn ends; only files under it can be uploaded.
const OutputsDir = "/mnt/session/outputs/"

const uploadTiming = "Nothing is uploaded now: the file is uploaded when this turn ends, so write it completely under " + OutputsDir + " before the turn ends. Only files directly in " + OutputsDir + " are collected, not files in subdirectories. If the file is missing then or cannot be attached, the reply of this turn says so. Recording the same path and target again changes nothing."

// UploadTarget is what a recorded upload attaches to.
type UploadTarget string

const (
	TargetIssue     UploadTarget = "issue"
	TargetComment   UploadTarget = "comment"
	TargetChatReply UploadTarget = "chat_reply"
	// TargetSkill imports the path as a new skill.
	TargetSkill UploadTarget = "skill"
)

type attachmentUploadArgs struct {
	Path     string       `json:"path"`
	Target   UploadTarget `json:"target"`
	TargetID string       `json:"target_id,omitempty"`
}

type skillImportPathArgs struct {
	Path string `json:"path"`
}

func addIntentTools(srv *mcp.Server, queries *db.Queries) {
	srv.AddTool(&mcp.Tool{
		Name: "attachment_upload",
		Description: "Attach a file from this sandbox to an issue, a comment, or the reply of this chat turn. " +
			"target is issue or comment (target_id is its UUID) or chat_reply (no target_id). " + uploadTiming,
		InputSchema: objectSchema(map[string]*jsonschema.Schema{
			"path":      {Type: "string", Description: "Absolute path of the file, directly in " + OutputsDir},
			"target":    {Type: "string", Enum: []any{string(TargetIssue), string(TargetComment), string(TargetChatReply)}},
			"target_id": {Type: "string", Description: "UUID of the issue or comment; omit for chat_reply"},
		}, "path", "target"),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var in attachmentUploadArgs
		if err := decodeStrict(req.Params.Arguments, &in); err != nil {
			return toolError(err.Error()), nil
		}
		var targetID pgtype.UUID
		switch in.Target {
		case TargetIssue, TargetComment:
			id, err := util.ParseUUID(in.TargetID)
			if err != nil {
				return toolError(fmt.Sprintf("target_id must be the %s's UUID", in.Target)), nil
			}
			targetID = id
		case TargetChatReply:
			if in.TargetID != "" {
				return toolError("chat_reply takes no target_id"), nil
			}
		default:
			return toolError("target must be issue, comment or chat_reply"), nil
		}
		return recordIntent(ctx, queries, req, in.Path, in.Target, targetID)
	})

	srv.AddTool(&mcp.Tool{
		Name: "skill_import_path",
		Description: "Import a skill from this sandbox: a .skill or .zip archive holding SKILL.md (pack a directory first). " +
			"For a URL, use skill_import. " + uploadTiming,
		InputSchema: objectSchema(map[string]*jsonschema.Schema{
			"path": {Type: "string", Description: "Absolute path of the .skill or .zip archive, directly in " + OutputsDir},
		}, "path"),
	}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var in skillImportPathArgs
		if err := decodeStrict(req.Params.Arguments, &in); err != nil {
			return toolError(err.Error()), nil
		}
		return recordIntent(ctx, queries, req, in.Path, TargetSkill, pgtype.UUID{})
	})
}

func recordIntent(ctx context.Context, queries *db.Queries, req *mcp.CallToolRequest, p string, target UploadTarget, targetID pgtype.UUID) (*mcp.CallToolResult, error) {
	caller, err := callerFrom(req)
	if err != nil {
		return nil, err
	}
	if p != path.Clean(p) || !strings.HasPrefix(p, OutputsDir) {
		return toolError("path must be an absolute, clean path under " + OutputsDir), nil
	}
	// The bridge collects only files directly in the directory; a path deeper
	// down would be recorded and then never uploaded.
	if strings.Contains(strings.TrimPrefix(p, OutputsDir), "/") {
		return toolError("path must be a file directly in " + OutputsDir + ", not in a subdirectory; move the file there"), nil
	}
	taskID, err := util.ParseUUID(caller.TaskID)
	if err != nil {
		return nil, err
	}
	workspaceID, err := util.ParseUUID(caller.WorkspaceID)
	if err != nil {
		return nil, err
	}
	row, err := queries.RecordTaskUploadIntent(ctx, db.RecordTaskUploadIntentParams{
		TaskID:      taskID,
		WorkspaceID: workspaceID,
		Path:        p,
		TargetType:  string(target),
		TargetID:    targetID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return toolError("the task of this token no longer exists"), nil
	}
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(map[string]any{
		"id":        util.UUIDToString(row.ID),
		"path":      row.Path,
		"target":    row.TargetType,
		"target_id": util.UUIDToPtr(row.TargetID),
		"status":    "recorded",
		"note":      uploadTiming,
	})
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(out)}}}, nil
}

func objectSchema(props map[string]*jsonschema.Schema, required ...string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Properties: props, Required: required, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}}}
}

func decodeStrict(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}
