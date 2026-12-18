-- name: PublishRuntimeLocalSkillSnapshot :one
INSERT INTO runtime_local_skill_snapshot AS current_snapshot
    (runtime_id, workspace_id, image_digest, generation, supported, skills, mcp_supported, mcp_servers)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (runtime_id) DO UPDATE SET
    image_digest = excluded.image_digest,
    generation = excluded.generation,
    supported = excluded.supported,
    skills = excluded.skills,
    mcp_supported = excluded.mcp_supported,
    mcp_servers = excluded.mcp_servers,
    verified_at = clock_timestamp()
WHERE current_snapshot.workspace_id = excluded.workspace_id
  AND (current_snapshot.mcp_supported IS NULL OR excluded.mcp_supported IS NOT NULL)
  AND (current_snapshot.generation < excluded.generation OR
       (current_snapshot.generation = excluded.generation
        AND current_snapshot.image_digest = excluded.image_digest
        AND current_snapshot.supported = excluded.supported
        AND current_snapshot.skills = excluded.skills
        AND current_snapshot.mcp_supported IS NOT DISTINCT FROM excluded.mcp_supported
        AND current_snapshot.mcp_servers IS NOT DISTINCT FROM excluded.mcp_servers))
RETURNING verified_at;

-- name: GetRuntimeLocalSkillSnapshot :one
SELECT * FROM runtime_local_skill_snapshot
WHERE runtime_id = $1 AND workspace_id = $2;
