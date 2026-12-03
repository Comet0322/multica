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

-- name: SettleTaskUploadIntent :one
-- Settles an intent once: the first outcome stays, settling it again returns
-- the row as it is (see GetTaskUploadIntent). No row when the intent is not
-- the task's or was settled already.
UPDATE task_upload_intent
SET settled_at = now(), outcome = @outcome, result_id = sqlc.narg(result_id), note = sqlc.narg(note)
WHERE id = @id AND task_id = @task_id AND settled_at IS NULL
RETURNING *;

-- name: GetTaskUploadIntent :one
SELECT * FROM task_upload_intent
WHERE id = $1 AND task_id = $2;
