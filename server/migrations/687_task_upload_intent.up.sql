-- A file an agent in a credential-less sandbox (Open Managed Agents) asked to
-- have uploaded: the Multica MCP tools attachment_upload and skill_import_path
-- record one row per (task, path, target); the bridge uploads the file with
-- the task token when the turn ends. path is a path inside the sandbox, never
-- read by the server.
--
-- target_type: issue and comment carry target_id; chat_reply is the reply the
-- chat turn produces; skill imports the path as a new skill. issue_id is the
-- task's issue, copied so deleting the issue sweeps its rows.
--
-- The unique index is built concurrently in 688. No foreign keys (repo rule).
CREATE TABLE IF NOT EXISTS task_upload_intent (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id UUID NOT NULL,
    workspace_id UUID NOT NULL,
    issue_id UUID,
    path TEXT NOT NULL,
    target_type TEXT NOT NULL CHECK (target_type IN ('issue', 'comment', 'chat_reply', 'skill')),
    target_id UUID,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((target_type IN ('issue', 'comment')) = (target_id IS NOT NULL))
);
