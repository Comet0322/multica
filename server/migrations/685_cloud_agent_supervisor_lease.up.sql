-- Who runs a provider's server-side bridges. One row per provider; a server
-- leads while its lease_until is in the future and renews it with one
-- conditional upsert, so the election needs no session state and works
-- through PgBouncer in any pool mode.
CREATE TABLE cloud_agent_supervisor_lease (
 provider text NOT NULL,
 owner_id text NOT NULL,
 lease_until timestamptz NOT NULL
);
