CREATE TABLE scim_token (
    id uuid PRIMARY KEY,
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    name text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    created_at timestamptz NOT NULL,
    created_by text NOT NULL,
    revoked_at timestamptz,
    last_used_at timestamptz
);

CREATE INDEX scim_token_tenant_ix ON scim_token (tenant_id, created_at DESC);
