ALTER TABLE runtime_local_skill_snapshot
    ADD COLUMN mcp_supported boolean,
    ADD COLUMN mcp_servers jsonb,
    ADD CONSTRAINT runtime_snapshot_mcp_pair CHECK (
        (mcp_supported IS NULL AND mcp_servers IS NULL) OR
        (mcp_supported IS NOT NULL AND mcp_servers IS NOT NULL AND
         jsonb_typeof(mcp_servers) = 'array' AND jsonb_array_length(mcp_servers) <= 256 AND
         (mcp_supported OR mcp_servers = '[]'::jsonb))
    );
