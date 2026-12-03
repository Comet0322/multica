-- Upsert key for RecordTaskUploadIntent and the per-task lookup.
CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS uq_task_upload_intent_key
    ON task_upload_intent (task_id, path, target_type, target_id) NULLS NOT DISTINCT;
