-- Dynamic client registration tokens and client-scoped application roles.

CREATE TABLE client_registration_token (
    id TEXT PRIMARY KEY,
    tenant_id TEXT NOT NULL REFERENCES app_tenant (id) ON DELETE CASCADE,
    token_hash BLOB NOT NULL UNIQUE,
    label TEXT NOT NULL DEFAULT '',
    created_by TEXT REFERENCES app_user (id) ON DELETE SET NULL,
    created_at TEXT NOT NULL,
    revoked_at TEXT
);
CREATE INDEX client_registration_token_tenant_ix ON client_registration_token (tenant_id, created_at);

CREATE TABLE client_role (
    id TEXT PRIMARY KEY,
    client_id TEXT NOT NULL REFERENCES oidc_client (client_id) ON DELETE CASCADE,
    key TEXT NOT NULL,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    UNIQUE (client_id, key)
);

CREATE TABLE client_role_binding (
    user_id TEXT NOT NULL REFERENCES app_user (id) ON DELETE CASCADE,
    client_role_id TEXT NOT NULL REFERENCES client_role (id) ON DELETE CASCADE,
    created_at TEXT NOT NULL,
    PRIMARY KEY (user_id, client_role_id)
);
CREATE INDEX client_role_binding_role_ix ON client_role_binding (client_role_id);
