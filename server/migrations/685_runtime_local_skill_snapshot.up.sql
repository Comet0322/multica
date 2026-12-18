CREATE TABLE runtime_local_skill_snapshot (
    runtime_id uuid PRIMARY KEY,
    workspace_id uuid NOT NULL,
    image_digest text NOT NULL,
    generation bigint NOT NULL CHECK (generation > 0),
    supported boolean NOT NULL,
    skills jsonb NOT NULL,
    verified_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
