ALTER TABLE task_upload_intent
    DROP COLUMN IF EXISTS note,
    DROP COLUMN IF EXISTS result_id,
    DROP COLUMN IF EXISTS outcome,
    DROP COLUMN IF EXISTS settled_at;
