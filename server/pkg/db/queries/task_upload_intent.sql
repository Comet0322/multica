-- name: RecordTaskUploadIntent :one
-- One row per (task, path, target): recording the same upload again returns
-- the existing row. No row when the task does not exist.
INSERT INTO task_upload_intent (task_id, workspace_id, issue_id, path, target_type, target_id)
SELECT t.id, @workspace_id, t.issue_id, @path, @target_type, sqlc.narg(target_id)
FROM agent_task_queue t
WHERE t.id = @task_id
ON CONFLICT (task_id, path, target_type, target_id) DO UPDATE
SET path = EXCLUDED.path
RETURNING *;

-- name: ListTaskUploadIntents :many
SELECT * FROM task_upload_intent
WHERE task_id = $1
ORDER BY created_at, id;
