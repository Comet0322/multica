-- name: PublishRuntimeLocalSkillSnapshot :one
INSERT INTO runtime_local_skill_snapshot AS current_snapshot
    (runtime_id, workspace_id, image_digest, generation, supported, skills)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (runtime_id) DO UPDATE SET
    image_digest = excluded.image_digest,
    generation = excluded.generation,
    supported = excluded.supported,
    skills = excluded.skills,
    verified_at = clock_timestamp()
WHERE current_snapshot.workspace_id = excluded.workspace_id
  AND (current_snapshot.generation < excluded.generation OR
       (current_snapshot.generation = excluded.generation
        AND current_snapshot.image_digest = excluded.image_digest
        AND current_snapshot.supported = excluded.supported
        AND current_snapshot.skills = excluded.skills))
RETURNING verified_at;

-- name: GetRuntimeLocalSkillSnapshot :one
SELECT * FROM runtime_local_skill_snapshot
WHERE runtime_id = $1 AND workspace_id = $2;
