-- How a recorded upload ended, so a bridge that retries after a crash or a
-- failed answer does not upload the same file twice. settled_at is NULL until
-- the bridge settles the intent; outcome says whether the file was uploaded
-- (result_id is the attachment or skill it became) or skipped (note says why,
-- and is shown to the agent's reader). The bridge sets all of them in one
-- statement. No foreign keys (repo rule).
ALTER TABLE task_upload_intent
    ADD COLUMN IF NOT EXISTS settled_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS outcome TEXT CHECK (outcome IN ('uploaded', 'skipped')),
    ADD COLUMN IF NOT EXISTS result_id UUID,
    ADD COLUMN IF NOT EXISTS note TEXT;
