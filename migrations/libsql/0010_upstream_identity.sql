CREATE TABLE upstream_identity (
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    provider TEXT NOT NULL,
    subject TEXT NOT NULL,
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    email TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    last_login_at TEXT NOT NULL,
    PRIMARY KEY (tenant_id, provider, subject)
);

CREATE INDEX upstream_identity_tenant_user_idx ON upstream_identity (tenant_id, user_id);
