CREATE TABLE upstream_identity (
    tenant_id uuid NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    provider text NOT NULL,
    subject text NOT NULL,
    user_id uuid NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    email text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL,
    last_login_at timestamptz NOT NULL,
    PRIMARY KEY (tenant_id, provider, subject)
);

CREATE INDEX upstream_identity_tenant_user_idx ON upstream_identity (tenant_id, user_id);
